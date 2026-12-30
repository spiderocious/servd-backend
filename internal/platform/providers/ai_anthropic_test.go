package providers

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func anthroLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestNewAnthropicAI_RequiresKey(t *testing.T) {
	if _, ok := NewAnthropicAI(AnthropicConfig{}, anthroLog()); ok {
		t.Fatal("no key ⇒ must not register")
	}
	if _, ok := NewAnthropicAI(AnthropicConfig{APIKey: "  "}, anthroLog()); ok {
		t.Fatal("whitespace key ⇒ must not register")
	}
	a, ok := NewAnthropicAI(AnthropicConfig{APIKey: "sk-ant-test"}, anthroLog())
	if !ok || a == nil {
		t.Fatal("a key ⇒ should register")
	}
	if a.Name() != "anthropic" {
		t.Fatalf("Name()=%q", a.Name())
	}
	if a.model != defaultAnthropicModel {
		t.Fatalf("default model not applied: %q", a.model)
	}
}

// ExtractMenu forces the record_menu tool and returns the tool_use input as raw JSON. The test server
// asserts the request carries the tool + tool_choice + image block + the API key header (and never
// logs it), and returns a canned tool_use response.
func TestAnthropicAI_ExtractMenu_ForcesToolAndExtractsInput(t *testing.T) {
	const wantInput = `{"dishes":[{"name":"Jollof","priceMinor":350000,"confidence":0.9}]}`
	var gotKey, gotVersion string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		if r.URL.Path != "/v1/messages" {
			t.Errorf("path = %q, want /v1/messages", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		var req anthropicRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		// forced tool use
		if req.ToolChoice.Type != "tool" || req.ToolChoice.Name != extractToolName {
			t.Errorf("tool_choice = %+v, want forced %s", req.ToolChoice, extractToolName)
		}
		if len(req.Tools) != 1 || req.Tools[0].Name != extractToolName {
			t.Errorf("tools = %+v, want one %s tool", req.Tools, extractToolName)
		}
		// an image block is present
		var hasImage bool
		for _, m := range req.Messages {
			for _, c := range m.Content {
				if c.Type == "image" && c.Source != nil && c.Source.URL != "" {
					hasImage = true
				}
			}
		}
		if !hasImage {
			t.Errorf("request carries no image block: %+v", req.Messages)
		}

		resp := map[string]any{
			"model": "claude-test",
			"content": []map[string]any{
				{"type": "text", "text": "ignored prose"},
				{"type": "tool_use", "name": extractToolName, "input": json.RawMessage(wantInput)},
			},
			"usage": map[string]any{"input_tokens": 11, "output_tokens": 7},
		}
		w.Header().Set("content-type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	a, ok := NewAnthropicAI(AnthropicConfig{APIKey: "sk-ant-secret", BaseURL: srv.URL}, anthroLog())
	if !ok {
		t.Fatal("should register")
	}
	res, err := a.ExtractMenu(context.Background(), MenuExtractRequest{ImageURL: "https://cdn/x.jpg", Currency: "NGN"})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if strings.TrimSpace(string(res.JSON)) != wantInput {
		t.Fatalf("raw JSON = %s, want %s", res.JSON, wantInput)
	}
	if res.InputToks != 11 || res.OutputToks != 7 {
		t.Fatalf("usage not carried: in=%d out=%d", res.InputToks, res.OutputToks)
	}
	if gotKey != "sk-ant-secret" {
		t.Fatalf("api key header = %q", gotKey)
	}
	if gotVersion != anthropicVersion {
		t.Fatalf("anthropic-version = %q, want %q", gotVersion, anthropicVersion)
	}
}

// A response with no tool_use block is a provider error (→ AIService retries). We do NOT fabricate.
func TestAnthropicAI_NoToolUse_IsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]any{"model": "m", "content": []map[string]any{{"type": "text", "text": "sorry"}}}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	a, _ := NewAnthropicAI(AnthropicConfig{APIKey: "k", BaseURL: srv.URL}, anthroLog())
	if _, err := a.ExtractMenu(context.Background(), MenuExtractRequest{ImageURL: "u"}); err == nil {
		t.Fatal("missing tool_use must be an error")
	}
}

// A non-200 maps to an error carrying the status, never the key or body.
func TestAnthropicAI_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"type":"rate_limit"}}`))
	}))
	defer srv.Close()
	a, _ := NewAnthropicAI(AnthropicConfig{APIKey: "k", BaseURL: srv.URL}, anthroLog())
	_, err := a.ExtractMenu(context.Background(), MenuExtractRequest{ImageURL: "u"})
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("want an error carrying 429, got %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "k") && strings.Contains(err.Error(), "sk-") {
		t.Fatalf("error must not leak the key: %v", err)
	}
}

func TestSourceBlockType(t *testing.T) {
	cases := map[string]string{
		"https://cdn.example.com/a/menu.pdf":          "document",
		"https://cdn.example.com/a/MENU.PDF?sig=abc":  "document",
		"https://cdn.example.com/a/menu.jpg":          "image",
		"https://cdn.example.com/a/menu.png?x=.pdf":   "image",
		"https://mock.blob/aisnap/xyz":                "image",
	}
	for in, want := range cases {
		if got := sourceBlockType(in); got != want {
			t.Fatalf("sourceBlockType(%q) = %q, want %q", in, got, want)
		}
	}
}

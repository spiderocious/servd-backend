package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"servd/backend/internal/platform/logging"
)

// AnthropicAI is the real AI provider (sprint-008 RFC-002 §3d). It drives Claude's Messages API with
// TOOL-USE / forced JSON so the model answers with a structured tool_use `input` rather than prose —
// far fewer parse failures than "please return JSON", so AIService's 3-attempt budget is spent on
// genuine content issues, not formatting. It returns the tool input as AIRawResult.JSON; VALIDATION
// stays in AIService, so this provider never shapes or trusts the content. A thin net/http client
// (no SDK dep), same approach as the payment providers. The API key is NEVER logged.
type AnthropicAI struct {
	httpClient *http.Client
	apiKey     string
	model      string
	baseURL    string
	log        *slog.Logger
}

// AnthropicConfig carries the key + optional overrides. Model/BaseURL default to sensible values.
type AnthropicConfig struct {
	APIKey  string
	Model   string // optional; empty → defaultAnthropicModel
	BaseURL string // optional; empty → https://api.anthropic.com
}

const (
	defaultAnthropicModel   = "claude-opus-4-8" // a current vision-capable Claude model
	defaultAnthropicBaseURL = "https://api.anthropic.com"
	anthropicVersion        = "2023-06-01"
	extractToolName         = "record_menu"
)

// NewAnthropicAI returns (impl, true) when an API key is present, else (nil, false) so the caller
// skips registration and "mock" stays active — mirroring the payment providers + R2.
func NewAnthropicAI(c AnthropicConfig, log *slog.Logger) (*AnthropicAI, bool) {
	key := strings.TrimSpace(c.APIKey)
	if key == "" {
		return nil, false
	}
	model := strings.TrimSpace(c.Model)
	if model == "" {
		model = defaultAnthropicModel
	}
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		base = defaultAnthropicBaseURL
	}
	return &AnthropicAI{
		httpClient: &http.Client{Timeout: 60 * time.Second}, // vision + extraction can be slow
		apiKey:     key,
		model:      model,
		baseURL:    base,
		log:        log,
	}, true
}

func (a *AnthropicAI) Name() string { return "anthropic" }

// recordMenuSchema is the tool input_schema the model must fill — the same shape AIService validates.
// Forcing a tool call pins the output structure; we still hard-validate server-side (defence in depth).
var recordMenuSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"isMenu":        map[string]any{"type": "boolean", "description": "true only if the image is a restaurant/food/drinks menu with dishes or prices. false for anything else (a food photo, a person, a receipt, a screenshot, a blank page)."},
		"notMenuReason": map[string]any{"type": "string", "description": "when isMenu is false: one short sentence saying what the image is instead"},
		"dishes": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":       map[string]any{"type": "string", "description": "the dish name exactly as printed. Never a section heading and never invented."},
					"priceMinor": map[string]any{"type": "integer", "description": "price in minor units (e.g. kobo/cents). 0 if no price is printed or you cannot read it — never guess."},
					"priceText":  map[string]any{"type": "string", "description": "the price copied exactly as printed (e.g. \"₦8,500\" or \"8500\"). Empty if none."},
					"confidence": map[string]any{"type": "number", "description": "0..1 confidence the NAME and the PRICE were both read correctly. Use <0.6 for blurry, cropped, tiny or dark text."},
					"category":   map[string]any{"type": "string", "description": "the printed section heading this dish sits under (e.g. \"Starters\", \"Drinks\"). Empty if the menu has no sections."},
					"variations": map[string]any{
						"type":        "array",
						"description": "sizes/portions printed for this dish (e.g. Small/Large). Include ONLY sizes that have a printed price; omit blank cells.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"label":      map[string]any{"type": "string"},
								"priceMinor": map[string]any{"type": "integer"},
							},
							"required": []string{"label", "priceMinor"},
						},
					},
				},
				"required": []string{"name", "priceMinor", "confidence"},
			},
		},
	},
	"required": []string{"isMenu", "dishes"},
}

// anthropic request/response shapes (only the fields we use).
type anthropicRequest struct {
	Model      string             `json:"model"`
	MaxTokens  int                `json:"max_tokens"`
	Tools      []anthropicTool    `json:"tools"`
	ToolChoice anthropicToolPick  `json:"tool_choice"`
	Messages   []anthropicMessage `json:"messages"`
}
type anthropicTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}
type anthropicToolPick struct {
	Type string `json:"type"` // "tool"
	Name string `json:"name"`
}
type anthropicMessage struct {
	Role    string             `json:"role"`
	Content []anthropicContent `json:"content"`
}
type anthropicContent struct {
	Type   string           `json:"type"` // "text" | "image" | "document" | "tool_use"
	Text   string           `json:"text,omitempty"`
	Source *anthropicImgSrc `json:"source,omitempty"`
	Name   string           `json:"name,omitempty"`  // tool_use: tool name
	Input  json.RawMessage  `json:"input,omitempty"` // tool_use: the structured input (what we want)
}
type anthropicImgSrc struct {
	Type string `json:"type"` // "url"
	URL  string `json:"url,omitempty"`
}

// sourceBlockType picks the Anthropic content block for a menu source: a PDF is a "document" block, anything
// else an "image" block (C-05 — PDF menus). Detected from the URL path extension, ignoring any query string.
func sourceBlockType(rawURL string) string {
	path := rawURL
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	if strings.HasSuffix(strings.ToLower(path), ".pdf") {
		return "document"
	}
	return "image"
}

type anthropicResponse struct {
	Model   string             `json:"model"`
	Content []anthropicContent `json:"content"`
	Usage   struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// ExtractMenu sends the image + a terse instruction and forces the record_menu tool. It returns the
// tool_use input as raw JSON (unvalidated — AIService is the gate). Transport / non-200 / missing
// tool_use all map to a Go error so AIService retries.
func (a *AnthropicAI) ExtractMenu(ctx context.Context, req MenuExtractRequest) (AIRawResult, error) {
	instruction := "You are transcribing a restaurant menu photo into structured data. Accuracy matters more than completeness: " +
		"it is far better to skip or flag a line you cannot read than to guess. Rules: " +
		"(1) If the image is not a menu (a photo of food, a person, a receipt, a screenshot, a blank or unreadable page), set isMenu=false, explain in notMenuReason, and return no dishes. " +
		"(2) Record only items actually printed on the menu, with the name exactly as written. NEVER invent, translate, complete or 'fix' a dish. " +
		"(3) Section headings (e.g. STARTERS, TAPAS, DRINKS) are NOT dishes — put them in each dish's category instead. " +
		"(4) Prices are in " + currencyLabel(req.Currency) + ". priceMinor is an integer in MINOR units (a printed 8,500 is 850000). Also copy the price exactly as printed into priceText. " +
		"If a price is blurry, cut off, hidden or missing, set priceMinor=0 and priceText=\"\" — do NOT estimate it. " +
		"(5) If a dish is offered in sizes or portions (a size grid), list each PRICED size under variations; leave out any blank cell. " +
		"(6) Set confidence 0..1 for how sure you are of BOTH name and price; use below 0.6 whenever the text is blurry, tiny, rotated, low-contrast or partly cropped."
	if h := strings.TrimSpace(req.Hint); h != "" {
		instruction += " Context from the owner: " + h
	}

	body := anthropicRequest{
		Model:     a.model,
		MaxTokens: 4096,
		Tools: []anthropicTool{{
			Name:        extractToolName,
			Description: "Record the dishes and prices read from a menu image.",
			InputSchema: recordMenuSchema,
		}},
		ToolChoice: anthropicToolPick{Type: "tool", Name: extractToolName},
		Messages: []anthropicMessage{{
			Role: "user",
			Content: []anthropicContent{
				{Type: sourceBlockType(req.ImageURL), Source: &anthropicImgSrc{Type: "url", URL: req.ImageURL}},
				{Type: "text", Text: instruction},
			},
		}},
	}

	resp, err := a.post(ctx, body)
	if err != nil {
		return AIRawResult{}, err
	}
	if resp.Error != nil {
		return AIRawResult{}, fmt.Errorf("anthropic: %s", resp.Error.Type)
	}
	// Pull the record_menu tool_use input out of the content blocks.
	for _, c := range resp.Content {
		if c.Type == "tool_use" && c.Name == extractToolName && len(c.Input) > 0 {
			return AIRawResult{
				JSON: c.Input, Model: resp.Model,
				InputToks: resp.Usage.InputTokens, OutputToks: resp.Usage.OutputTokens,
			}, nil
		}
	}
	return AIRawResult{}, fmt.Errorf("anthropic: no %s tool_use in response", extractToolName)
}

func (a *AnthropicAI) post(ctx context.Context, body anthropicRequest) (anthropicResponse, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return anthropicResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+"/v1/messages", bytes.NewReader(b))
	if err != nil {
		return anthropicResponse{}, err
	}
	httpReq.Header.Set("content-type", "application/json")
	httpReq.Header.Set("x-api-key", a.apiKey) // NEVER logged
	httpReq.Header.Set("anthropic-version", anthropicVersion)

	res, err := a.httpClient.Do(httpReq)
	if err != nil {
		return anthropicResponse{}, fmt.Errorf("anthropic: transport: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return anthropicResponse{}, fmt.Errorf("anthropic: read body: %w", err)
	}
	if res.StatusCode >= 400 {
		// Surface the status (never the key); the body may echo request content, so don't log it.
		logging.FromContext(ctx, a.log).Warn("anthropic call failed", "status", res.StatusCode, "model", a.model)
		return anthropicResponse{}, fmt.Errorf("anthropic: http %d", res.StatusCode)
	}
	var out anthropicResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return anthropicResponse{}, fmt.Errorf("anthropic: decode: %w", err)
	}
	return out, nil
}

// currencyLabel is a tiny display helper for the prompt — the model only needs the unit context; we
// still parse prices to minor units ourselves. Falls back to the raw code.
func currencyLabel(code string) string {
	c := strings.ToUpper(strings.TrimSpace(code))
	if c == "" {
		return "the local currency"
	}
	return c
}

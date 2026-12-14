package notify

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// resendProvider sends mail through Resend's REST API (POST https://api.resend.com/emails).
// It holds no Servd data beyond the API key and is safe for concurrent use.
type resendProvider struct {
	apiKey  string
	baseURL string // override for tests; defaults to Resend's API
	http    *http.Client
}

// ResendOption configures the provider (used by tests to point at a stub server).
type ResendOption func(*resendProvider)

func withResendBaseURL(u string) ResendOption { return func(p *resendProvider) { p.baseURL = u } }
func withResendHTTPClient(c *http.Client) ResendOption {
	return func(p *resendProvider) { p.http = c }
}

// NewResend builds a Resend-backed Sender. The key never leaves this struct.
func NewResend(apiKey string, opts ...ResendOption) Sender {
	p := &resendProvider{
		apiKey:  apiKey,
		baseURL: "https://api.resend.com",
		http:    &http.Client{Timeout: 15 * time.Second},
	}
	for _, o := range opts {
		o(p)
	}
	return p
}

func (p *resendProvider) Name() string { return "resend" }

// --- wire types: exact Resend JSON keys ---

type resendAttachment struct {
	Filename    string `json:"filename"`
	Content     string `json:"content"` // base64
	ContentType string `json:"content_type,omitempty"`
}

type resendTag struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type resendRequest struct {
	From        string             `json:"from"`
	To          []string           `json:"to"`
	ReplyTo     string             `json:"reply_to,omitempty"`
	Subject     string             `json:"subject"`
	HTML        string             `json:"html,omitempty"`
	Text        string             `json:"text,omitempty"`
	Attachments []resendAttachment `json:"attachments,omitempty"`
	Tags        []resendTag        `json:"tags,omitempty"`
}

type resendResponse struct {
	ID string `json:"id"`
}

func (p *resendProvider) Send(ctx context.Context, e Email) error {
	if p.apiKey == "" {
		return fmt.Errorf("resend: no API key configured")
	}
	if len(e.To) == 0 {
		return fmt.Errorf("resend: no recipients")
	}

	body := resendRequest{
		From:    e.From,
		To:      e.To,
		ReplyTo: e.ReplyTo,
		Subject: e.Subject,
		HTML:    e.HTML,
		Text:    e.Text,
	}
	for _, a := range e.Attachments {
		body.Attachments = append(body.Attachments, resendAttachment{
			Filename:    a.Filename,
			Content:     base64.StdEncoding.EncodeToString(a.Content),
			ContentType: a.ContentType,
		})
	}
	for k, v := range e.Tags {
		body.Tags = append(body.Tags, resendTag{Name: sanitizeTag(k), Value: sanitizeTag(v)})
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("resend: marshal: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/emails", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("resend: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.http.Do(req)
	if err != nil {
		return fmt.Errorf("resend: request failed: %w", err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Resend returns a JSON error body; surface it (never the key, which isn't echoed back).
		return fmt.Errorf("resend: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var out resendResponse
	_ = json.Unmarshal(raw, &out) // id is best-effort; a 2xx already means accepted
	return nil
}

// sanitizeTag coerces a tag key/value into Resend's allowed charset [A-Za-z0-9_-], max 256.
func sanitizeTag(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 256 {
			break
		}
	}
	return b.String()
}

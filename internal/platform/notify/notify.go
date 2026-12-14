// Package notify is the delivery layer for Servd's outbound email. It is deliberately split
// from internal/platform/mail, which only RENDERS messages: this package decides HOW a rendered
// message leaves the building.
//
// Separation of concerns:
//   - mail.*      : booking -> Subject/HTML/Text/Calendar  (pure, no I/O, fully tested)
//   - notify.Sender : a provider that puts an Email on the wire  (Resend today, SMTP/SES tomorrow)
//   - notify.Notifier : the orchestrator feature code calls; turns a booking into both emails
//     and hands them to the Sender, asynchronously and fail-safe.
//
// Switching providers is a one-line wiring change in the composition root (server.go): build a
// different Sender. Nothing above this package names "Resend".
package notify

import "context"

// Attachment is a file carried with an email (we use it for the .ics calendar invite).
type Attachment struct {
	Filename    string
	ContentType string
	// Content is the raw file bytes; the provider encodes it as it requires (Resend wants base64).
	Content []byte
}

// Email is a provider-agnostic message ready to send. A Sender maps this onto its own API.
type Email struct {
	From        string   // "Servd <no-reply@getservd.io>"
	To          []string // one or more recipients
	ReplyTo     string   // optional; where a human reply should land
	Subject     string
	HTML        string
	Text        string // plain-text alternative
	Attachments []Attachment
	// Tags are optional provider metadata for filtering/analytics (e.g. {"kind":"demo-customer"}).
	Tags map[string]string
}

// Sender is the seam every email provider implements. Keep it this small: one verb, one error.
// Implementations must be safe for concurrent use (the Notifier sends from goroutines).
type Sender interface {
	// Send delivers one Email. It returns an error only for a genuine delivery failure; a
	// provider that accepts the message for later delivery returns nil.
	Send(ctx context.Context, e Email) error
	// Name identifies the provider for logs ("resend", "noop").
	Name() string
}

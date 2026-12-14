package notify

import (
	"context"
	"log/slog"
)

// noopProvider is the Sender used when no real provider is configured (no API key, or
// MAIL_PROVIDER=noop). It never sends: it logs what WOULD have been sent, so local dev and
// boot never depend on an outbound mail service. This keeps the "app refuses nothing it can
// safely degrade" posture — a missing mail key must not break the booking endpoint.
type noopProvider struct {
	log *slog.Logger
}

// NewNoop returns a Sender that only logs. Pass the app logger (or nil for a silent one).
func NewNoop(log *slog.Logger) Sender {
	if log == nil {
		log = slog.Default()
	}
	return &noopProvider{log: log}
}

func (n *noopProvider) Name() string { return "noop" }

func (n *noopProvider) Send(_ context.Context, e Email) error {
	n.log.Info("mail not sent (noop provider)",
		"to", e.To,
		"subject", e.Subject,
		"reply_to", e.ReplyTo,
		"attachments", len(e.Attachments),
	)
	return nil
}

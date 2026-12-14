package notify

import (
	"context"
	"fmt"
	"log/slog"

	"servd/backend/internal/platform/mail"
)

// Config holds everything the Notifier needs that isn't the booking itself. It is built once
// at boot from env (see config.MailConfig) and never mutated.
type Config struct {
	From           string   // "Servd <no-reply@getservd.io>" — a VERIFIED Resend sender
	TeamRecipients []string // team inbox(es): feranmi@getservd.io, tariq@getservd.io
	// ReplyTo, when set, overrides the team inbox used as the customer email's Reply-To.
	// When empty, the first team recipient is used.
	ReplyTo string
	// mail.Config bits:
	AssetBase string // https://getservd.io/email  (public PNG host)
	SiteURL   string // https://getservd.io
}

func (c Config) teamReplyTo() string {
	if c.ReplyTo != "" {
		return c.ReplyTo
	}
	if len(c.TeamRecipients) > 0 {
		return c.TeamRecipients[0]
	}
	return ""
}

func (c Config) mailConfig() mail.Config {
	return mail.Config{AssetBase: c.AssetBase, SiteURL: c.SiteURL, TeamEmail: c.teamReplyTo()}
}

// Notifier renders a booking's emails and sends them through the configured Sender. Feature
// code depends on the Notifier interface (below), never on this struct or on a provider.
type Notifier interface {
	// SendBookingEmails renders and sends BOTH emails (customer + team) for one new booking.
	// It is synchronous and returns the first error; callers that must not block (the HTTP
	// request path) should call it in a goroutine via NotifyBookingAsync.
	SendBookingEmails(ctx context.Context, b mail.Booking) error
}

type notifier struct {
	sender Sender
	cfg    Config
	log    *slog.Logger
}

// New builds a Notifier. sender decides the provider (Resend/noop); swapping it is the only
// change needed to change providers.
func New(sender Sender, cfg Config, log *slog.Logger) Notifier {
	if log == nil {
		log = slog.Default()
	}
	return &notifier{sender: sender, cfg: cfg, log: log}
}

func (n *notifier) SendBookingEmails(ctx context.Context, b mail.Booking) error {
	mc := n.cfg.mailConfig()

	// Customer email: To the booker, Reply-To the team inbox (per HANDOFF rule 5).
	cust, err := mail.CustomerEmail(b, mc)
	if err != nil {
		return fmt.Errorf("render customer email: %w", err)
	}
	custEmail := Email{
		From:        n.cfg.From,
		To:          []string{b.Email},
		ReplyTo:     n.cfg.teamReplyTo(),
		Subject:     cust.Subject,
		HTML:        cust.HTML,
		Text:        cust.Text,
		Attachments: calAttachment(cust.Calendar),
		Tags:        map[string]string{"kind": "demo-customer", "mode": b.Mode},
	}

	// Team email: To the team inbox(es), Reply-To the customer (per HANDOFF rule 5).
	team, err := mail.TeamEmail(b, mc)
	if err != nil {
		return fmt.Errorf("render team email: %w", err)
	}
	teamEmail := Email{
		From:        n.cfg.From,
		To:          n.cfg.TeamRecipients,
		ReplyTo:     b.Email,
		Subject:     team.Subject,
		HTML:        team.HTML,
		Text:        team.Text,
		Attachments: calAttachment(team.Calendar),
		Tags:        map[string]string{"kind": "demo-team", "mode": b.Mode},
	}

	// Send both; collect the first error but attempt both so one failure doesn't drop the other.
	var firstErr error
	if err := n.sender.Send(ctx, custEmail); err != nil {
		n.log.Error("send customer demo email", "provider", n.sender.Name(), "to", b.Email, "err", err)
		firstErr = err
	} else {
		n.log.Info("sent customer demo email", "provider", n.sender.Name(), "to", b.Email, "booking", b.ID)
	}
	if err := n.sender.Send(ctx, teamEmail); err != nil {
		n.log.Error("send team demo email", "provider", n.sender.Name(), "to", n.cfg.TeamRecipients, "err", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		n.log.Info("sent team demo email", "provider", n.sender.Name(), "to", n.cfg.TeamRecipients, "booking", b.ID)
	}
	return firstErr
}

func calAttachment(ics string) []Attachment {
	if ics == "" {
		return nil
	}
	return []Attachment{{
		Filename:    mail.CalendarFile,
		ContentType: mail.CalendarType,
		Content:     []byte(ics),
	}}
}

package providers

import (
	"context"
	"log/slog"

	"servd/backend/internal/platform/notify"
)

// resendEmailer adapts the notify package's tested Resend client to the providers.Emailer seam.
// The identity module (and any other) resolves an Emailer from the registry and sends OTP/
// transactional mail through it without knowing the vendor. We reuse notify.NewResend rather than
// a second HTTP client, so there is one place the Resend wire contract lives.
type resendEmailer struct {
	sender notify.Sender
	from   string
}

// NewResendEmailer builds the Emailer. `from` is the verified sender used when a message omits one.
func NewResendEmailer(apiKey, from string, _ *slog.Logger) Emailer {
	return &resendEmailer{sender: notify.NewResend(apiKey), from: from}
}

func (e *resendEmailer) Name() string { return "resend" }

func (e *resendEmailer) SendEmail(ctx context.Context, msg Email) error {
	return e.sender.Send(ctx, notify.Email{
		From:    e.from,
		To:      msg.To,
		Subject: msg.Subject,
		HTML:    msg.HTML,
		Text:    msg.Text,
	})
}

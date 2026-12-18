package providers

import (
	"context"
	"fmt"
	"log/slog"

	"servd/backend/internal/platform/logging"
)

// emailOtpSender delivers the one-time login/signup code as an email, reusing whatever Emailer it
// wraps (the real Resend emailer in production) rather than a second vendor integration. This is the
// narrow fix for the prod bug where provider.otp was "mock" (code only logged, never sent) and no
// real OTP sender existed: "send an OTP" is just "send a transactional email whose body is the code".
//
// Scope note (deliberate): today it handles the "email" channel only — there is no SMS/WhatsApp
// vendor wired yet. A non-email Recipient.Channel is a clear error rather than a silent drop, so if
// an SMS OTP is ever requested before a sender exists, it fails loudly. The broader "a provider
// declares the channels it supports" refactor is tracked separately; this keeps the OtpSender seam
// intact and simply routes email OTPs through the active Emailer.
type emailOtpSender struct {
	emailer Emailer
	log     *slog.Logger
}

// NewEmailOtpSender wraps an Emailer so OTP codes go out as email. Registered under "email" so
// selecting provider.otp="email" picks it. The emailer it wraps is the same one provider.email
// resolves, so there is one Resend integration, not two.
func NewEmailOtpSender(emailer Emailer, log *slog.Logger) OtpSender {
	return &emailOtpSender{emailer: emailer, log: log}
}

func (e *emailOtpSender) Name() string { return "email" }

func (e *emailOtpSender) SendOTP(ctx context.Context, to Recipient, code string) error {
	if to.Channel != "" && to.Channel != "email" {
		return fmt.Errorf("email otp sender: unsupported channel %q (only email is wired today)", to.Channel)
	}
	if to.Address == "" {
		return fmt.Errorf("email otp sender: empty recipient address")
	}
	msg := Email{
		To:      []string{to.Address},
		Subject: "Your Servd verification code",
		HTML:    otpEmailHTML(code),
		Text:    otpEmailText(code),
	}
	if err := e.emailer.SendEmail(ctx, msg); err != nil {
		return fmt.Errorf("email otp send: %w", err)
	}
	// Never log the code (unlike the mock, which does so as a dev convenience) — this is the real path.
	logging.FromContext(ctx, e.log).Info("otp email sent", "to", mask(to.Address), "via", e.emailer.Name())
	return nil
}

// otpEmailText is the plain-text fallback body.
func otpEmailText(code string) string {
	return fmt.Sprintf(
		"Your Servd verification code is %s.\n\nIt expires in 10 minutes. "+
			"If you didn't request this, you can ignore this email.",
		code,
	)
}

// otpEmailHTML is a minimal, single-column HTML body — big code, short instruction. Kept inline and
// dependency-free (no template engine) so the OTP path has nothing extra that can break at send time.
func otpEmailHTML(code string) string {
	return fmt.Sprintf(`<!doctype html>
<html>
  <body style="margin:0;padding:0;background:#f6f7f9;font-family:-apple-system,Segoe UI,Roboto,Helvetica,Arial,sans-serif;">
    <table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:#f6f7f9;padding:32px 0;">
      <tr>
        <td align="center">
          <table role="presentation" width="440" cellpadding="0" cellspacing="0" style="background:#ffffff;border-radius:12px;padding:32px;max-width:440px;">
            <tr><td style="font-size:18px;font-weight:600;color:#111827;padding-bottom:8px;">Verify it's you</td></tr>
            <tr><td style="font-size:14px;color:#6b7280;line-height:20px;padding-bottom:24px;">Enter this code to continue signing in to Servd. It expires in 10 minutes.</td></tr>
            <tr>
              <td align="center" style="padding:16px 0;">
                <div style="font-size:34px;font-weight:700;letter-spacing:10px;color:#111827;background:#f3f4f6;border-radius:10px;padding:16px 0;">%s</div>
              </td>
            </tr>
            <tr><td style="font-size:12px;color:#9ca3af;line-height:18px;padding-top:24px;">If you didn't request this, you can safely ignore this email — no one can sign in without the code.</td></tr>
          </table>
        </td>
      </tr>
    </table>
  </body>
</html>`, code)
}

package providers

import (
	"context"
	"fmt"
	"log/slog"

	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/transactional"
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
	emailer     Emailer
	assetBase   string
	siteURL     string
	accountsURL string
	log         *slog.Logger
}

// NewEmailOtpSender wraps an Emailer so OTP codes go out as email. Registered under "email" so
// selecting provider.otp="email" picks it. The emailer it wraps is the same one provider.email
// resolves, so there is one Resend integration, not two. assetBase/siteURL feed the designed
// verify-email template (sprint 019 F4 · email 01); accountsURL is the login front door the
// "verify with one click" link targets (hosting/domains.md).
func NewEmailOtpSender(emailer Emailer, assetBase, siteURL, accountsURL string, log *slog.Logger) OtpSender {
	return &emailOtpSender{emailer: emailer, assetBase: assetBase, siteURL: siteURL, accountsURL: accountsURL, log: log}
}

func (e *emailOtpSender) Name() string { return "email" }

func (e *emailOtpSender) SendOTP(ctx context.Context, to Recipient, code string) error {
	if to.Channel != "" && to.Channel != "email" {
		return fmt.Errorf("email otp sender: unsupported channel %q (only email is wired today)", to.Channel)
	}
	if to.Address == "" {
		return fmt.Errorf("email otp sender: empty recipient address")
	}
	// The OTP primitive carries only the code + address, so the designed verify-email (01) renders with
	// a generic greeting; it's still the on-brand template, not the old bare HTML.
	r, err := transactional.VerifyOTP(code, to.Address, e.assetBase, e.siteURL, e.accountsURL)
	if err != nil {
		return fmt.Errorf("email otp render: %w", err)
	}
	msg := Email{To: []string{to.Address}, Subject: r.Subject, HTML: r.HTML, Text: r.Text}
	if err := e.emailer.SendEmail(ctx, msg); err != nil {
		return fmt.Errorf("email otp send: %w", err)
	}
	// Never log the code (unlike the mock, which does so as a dev convenience) — this is the real path.
	logging.FromContext(ctx, e.log).Info("otp email sent", "to", mask(to.Address), "via", e.emailer.Name())
	return nil
}

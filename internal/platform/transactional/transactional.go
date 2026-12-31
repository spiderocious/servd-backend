// Package transactional renders and sends Servd's designed transactional emails (sprint 019 F4).
//
// The templates live in internal/platform/mail/templates/transactional/*.{html,txt} and are GENERATED
// from the kit in ai-engineering/sprints/019…/email-tooling/gen.go — never hand-edit the output files.
// This package embeds them, exposes a typed data struct per email + a Subject per email, renders both
// the HTML and the plain-text alternative, and sends through the provider Emailer (Resend).
//
// Sending is idempotent and auditable via transactional_email_log (see the worker dispatcher): a
// logical send is claimed by a dedupe_key before the provider call, so an at-least-once outbox
// redelivery never re-sends.
package transactional

import (
	"bytes"
	"embed"
	"fmt"
	htmltpl "html/template"
	"strings"
	texttpl "text/template"
)

//go:embed templates
var files embed.FS

var (
	htmlSet = htmltpl.Must(htmltpl.ParseFS(files, "templates/*.html"))
	textSet = texttpl.Must(texttpl.ParseFS(files, "templates/*.txt"))
)

// Common carries the fields every template references: the asset host, the site URL, and (for the
// footer/greeting) the recipient's name + restaurant. Each email's data embeds it.
type Common struct {
	AssetBase string // https host for the email PNGs, no trailing slash (…/email)
	SiteURL   string // https://getservd.io
	Name      string // recipient first name; "" renders "Hi there,"
}

// Rendered is a ready-to-send message.
type Rendered struct {
	Subject string
	HTML    string
	Text    string
}

// subjects maps a template stem to its subject line. Keep in sync with the template set.
var subjects = map[string]string{
	"01-verify-email":           "Your Servd code",
	"02-welcome":                "Welcome to Servd — your trial has started",
	"03-staff-invite":           "You're invited to join {{.RestaurantName}} on Servd",
	"04-trial-ending":           "Your Servd trial ends on {{.TrialEndDate}}",
	"05-password-reset":         "Reset your Servd password",
	"06-new-sign-in":            "New sign-in to your Servd account",
	"07-setup-nudge":            "Your menu is still empty",
	"08-trial-last-day":         "Your Servd trial ends tonight",
	"09-subscription-started":   "You're all set on Servd",
	"10-payment-receipt":        "Your Servd receipt",
	"11-payment-failed":         "We couldn't take your Servd payment",
	"12-subscription-cancelled": "Your Servd subscription is cancelled",
	"13-aisnap-upsell":          "Turn a photo into a menu with AI Snap",
	"14-daily-summary":          "Yesterday at {{.RestaurantName}}",
	"15-aisnap-ready":           "Your menu is ready to review",
	"16-payout-account-changed": "Your Servd payout account changed",
	"17-guest-receipt":          "Your receipt from {{.RestaurantName}}",
	"18-account-created":        "Your Servd account is ready",
	"19-payout-confirm-otp":     "Confirm your new Servd payout account",
	"20-support-ack":            "We got your message — {{.Reference}}",
	"21-support-reply":          "Servd support replied — {{.Reference}}",
}

// Render fills the named template (stem, e.g. "10-payment-receipt") with data, producing HTML + text +
// a resolved subject. data must be the matching typed struct for that stem (see data.go). A missing
// template, a bad field, or an unresolved subject is an error — callers never ship a half-rendered mail.
func Render(name string, data any) (Rendered, error) {
	subjTpl, ok := subjects[name]
	if !ok {
		return Rendered{}, fmt.Errorf("transactional: no subject for %q", name)
	}
	subject, err := execText("subject:"+name, subjTpl, data)
	if err != nil {
		return Rendered{}, fmt.Errorf("transactional: subject %q: %w", name, err)
	}

	var htmlBuf bytes.Buffer
	if err := htmlSet.ExecuteTemplate(&htmlBuf, name+".html", data); err != nil {
		return Rendered{}, fmt.Errorf("transactional: render html %q: %w", name, err)
	}
	var textBuf bytes.Buffer
	if err := textSet.ExecuteTemplate(&textBuf, name+".txt", data); err != nil {
		return Rendered{}, fmt.Errorf("transactional: render text %q: %w", name, err)
	}
	return Rendered{Subject: subject, HTML: htmlBuf.String(), Text: textBuf.String()}, nil
}

// VerifyOTP renders the designed verify-email (01) for the OTP primitive, which only has the code +
// the recipient address (no personalization). Returns subject, html, text ready for the Emailer. The
// greeting falls back to "Hi there,". cfg supplies the asset host + site URL.
func VerifyOTP(code, email, assetBase, siteURL, accountsURL string) (Rendered, error) {
	// The "verify with one click" link is a sign-in, so it goes to the accounts login front door
	// (accounts.getservd.io), never the marketing site (hosting/domains.md). Fall back to siteURL only
	// if accountsURL wasn't configured, so the link is never empty.
	verify := accountsURL
	if verify == "" {
		verify = siteURL
	}
	return Render("01-verify-email", VerifyData{
		Common:         Common{AssetBase: assetBase, SiteURL: siteURL, Name: ""},
		RestaurantName: "your restaurant",
		Code:           code,
		Email:          email,
		VerifyURL:      verify + "/login",
	})
}

// Names returns every template stem the package can render (sorted-ish; map order not guaranteed).
func Names() []string {
	out := make([]string, 0, len(subjects))
	for k := range subjects {
		out = append(out, k)
	}
	return out
}

func execText(name, tpl string, data any) (string, error) {
	t, err := texttpl.New(name).Parse(tpl)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	return strings.TrimSpace(b.String()), nil
}

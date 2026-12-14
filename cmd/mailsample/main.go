// Command mailsample renders and sends one of every demo-booking email the forms can produce,
// to the addresses given, so a human can check them in real inboxes (Gmail, Outlook, Apple Mail).
//
// It is a throwaway operator tool, NOT part of the running service. It reuses the exact same
// renderer (internal/platform/mail) and provider (internal/platform/notify) the API uses, so
// what lands in the inbox is what a real booking would send.
//
// Usage:
//
//	RESEND_API_KEY=re_... \
//	MAIL_FROM="Servd <no-reply@getservd.io>" \
//	go run ./cmd/mailsample -to devferanmi@gmail.com,feranmidev@gmail.com
//
// With no key (or MAIL_PROVIDER=noop) it prints what it WOULD send without sending.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"servd/backend/internal/platform/mail"
	"servd/backend/internal/platform/notify"
)

func main() {
	var (
		toFlag   = flag.String("to", "devferanmi@gmail.com,feranmidev@gmail.com", "comma-separated recipients for BOTH the customer and team sample emails")
		fromFlag = flag.String("from", env("MAIL_FROM", "Servd <no-reply@getservd.io>"), "verified Resend sender")
		provider = flag.String("provider", env("MAIL_PROVIDER", "resend"), "resend | noop")
		pause    = flag.Duration("pause", 600*time.Millisecond, "delay between sends (stay under Resend's rate limit)")
	)
	flag.Parse()

	recipients := splitCSV(*toFlag)
	if len(recipients) == 0 {
		fmt.Fprintln(os.Stderr, "no -to recipients")
		os.Exit(2)
	}

	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	var sender notify.Sender
	key := strings.TrimSpace(os.Getenv("RESEND_API_KEY"))
	if *provider == "resend" && key != "" {
		sender = notify.NewResend(key)
		log.Info("sending via Resend", "from", *fromFlag, "to", recipients)
	} else {
		sender = notify.NewNoop(log)
		log.Warn("no RESEND_API_KEY / provider=noop — printing samples, NOT sending")
	}

	// Reply-To must be a single valid address (Resend rejects a comma-joined list in reply_to).
	// For samples, the first recipient stands in for the team inbox.
	teamInbox := recipients[0]
	mailCfg := mail.Config{
		AssetBase: env("MAIL_ASSET_BASE", "https://servd-backend.brimble.app/email"),
		SiteURL:   env("MAIL_SITE_URL", "https://getservd.io"),
		TeamEmail: teamInbox,
	}

	ctx := context.Background()
	var sent, failed int
	for _, sc := range scenarios() {
		b := sc.booking
		// Customer-facing email (what the person who booked receives), sent to the sample inboxes.
		cust, err := mail.CustomerEmail(b, mailCfg)
		if err != nil {
			log.Error("render customer", "scenario", sc.name, "err", err)
			failed++
			continue
		}
		if send(ctx, sender, log, *fromFlag, recipients, teamInbox, prefix(sc.name, "CUSTOMER", cust.Subject), cust) {
			sent++
		} else {
			failed++
		}
		time.Sleep(*pause)

		// Team-facing email (the internal notification with the whole form), also to the inboxes.
		team, err := mail.TeamEmail(b, mailCfg)
		if err != nil {
			log.Error("render team", "scenario", sc.name, "err", err)
			failed++
			continue
		}
		if send(ctx, sender, log, *fromFlag, recipients, b.Email, prefix(sc.name, "TEAM", team.Subject), team) {
			sent++
		} else {
			failed++
		}
		time.Sleep(*pause)
	}

	log.Info("done", "sent", sent, "failed", failed, "recipients", len(recipients))
	if failed > 0 {
		os.Exit(1)
	}
}

func send(ctx context.Context, s notify.Sender, log *slog.Logger, from string, to []string, replyTo, subject string, m mail.Message) bool {
	e := notify.Email{
		From: from, To: to, ReplyTo: replyTo,
		Subject: subject, HTML: m.HTML, Text: m.Text,
		Attachments: []notify.Attachment{{Filename: mail.CalendarFile, ContentType: mail.CalendarType, Content: []byte(m.Calendar)}},
	}
	if err := s.Send(ctx, e); err != nil {
		log.Error("send failed", "subject", subject, "err", err)
		return false
	}
	log.Info("sent", "subject", subject)
	return true
}

// prefix tags the subject so the tester can tell samples apart in the inbox.
func prefix(scenario, side, subject string) string {
	return fmt.Sprintf("[SAMPLE %s · %s] %s", side, scenario, subject)
}

type scenario struct {
	name    string
	booking mail.Booking
}

// scenarios covers every distinct email the booking forms can produce: customer + team × the
// three meeting modes, plus the no-phone edge case and the skipped-answer fallbacks.
func scenarios() []scenario {
	base := func(mode string) mail.Booking {
		return mail.Booking{
			ID:         newID(),
			RequestID:  "sample-" + mode,
			Source:     "landing-page",
			Name:       "Adaeze Okafor",
			Email:      "adaeze@example.com",
			Phone:      "0803 000 0000",
			Restaurant: "Peppersoup Villa",
			Type:       "cafe",
			Tables:     "11-25",
			Locations:  "2-3",
			Plan:       "pro",
			Mode:       mode,
			StartsAt:   nextSaturday(),
			CreatedAt:  time.Now(),
		}
	}

	videoNoPlan := base("video_call")
	videoNoPlan.Plan = "" // "Not sure yet"

	phoneWith := base("phone_call")

	phoneNoNumber := base("phone_call")
	phoneNoNumber.Phone = "" // triggers the "send us your number" / "get a phone number" copy

	inPersonSparse := base("in_person")
	inPersonSparse.Tables = "" // "Not given"
	inPersonSparse.Plan = ""   // "Not sure yet"

	return []scenario{
		{"video-call", videoNoPlan},
		{"phone-call-with-number", phoneWith},
		{"phone-call-no-number", phoneNoNumber},
		{"in-person-sparse", inPersonSparse},
	}
}

// nextSaturday returns the next Saturday at 10:00 Lagos time (a valid, non-Sunday demo slot).
func nextSaturday() time.Time {
	lagos := time.FixedZone("WAT", 60*60)
	now := time.Now().In(lagos)
	d := (int(time.Saturday) - int(now.Weekday()) + 7) % 7
	if d == 0 {
		d = 7
	}
	s := now.AddDate(0, 0, d)
	return time.Date(s.Year(), s.Month(), s.Day(), 10, 0, 0, 0, lagos)
}

func newID() string { return fmt.Sprintf("%012x", time.Now().UnixNano()&0xffffffffffff) }

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

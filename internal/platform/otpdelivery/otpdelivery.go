// Package otpdelivery moves OTP email delivery off the request path. The API issues the code into
// Redis (as always) and enqueues an `otp.deliver` outbox event; the worker drains it, reads the LIVE
// code back from Redis and sends it through the active provider. A provider outage therefore no
// longer stalls or fails /auth/login|signup — the worker retries with backoff until the code expires.
//
// The code NEVER enters Postgres (see auth.OTPStore): the event carries only the store id and the
// recipient, and the worker peeks the code at send time. A resend that re-issues the code is picked
// up automatically — the worker always sends the newest live one.
package otpdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/outbox"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/transactional"
)

// Kind is the outbox event kind for an OTP delivery request.
const Kind = "otp.deliver"

// Purpose picks the message flavour the worker sends.
type Purpose string

const (
	PurposeUser  Purpose = "user"  // owner/staff login or signup → the active OtpSender
	PurposeAdmin Purpose = "admin" // operator console sign-in → a plain transactional email
	// PurposePayoutAccount confirms a NEW payout bank account (step 2 of adding one). It must never be
	// worded as a sign-in code, so it goes out as its own transactional email.
	PurposePayoutAccount Purpose = "payout_account"
)

// Payload is the event body. No code in here — by design.
type Payload struct {
	ID      string  `json:"id"` // OTPStore id the code was issued under (email, or "admin:<uuid>")
	To      string  `json:"to"`
	Purpose Purpose `json:"purpose"`
}

// Queue enqueues delivery requests. It is a single outbox INSERT, atomic by itself, so it takes the
// pool directly instead of opening a transaction.
type Queue struct{ q db.DBTX }

// NewQueue builds the enqueuer over a pool (anything satisfying the sqlc DBTX).
func NewQueue(q db.DBTX) *Queue { return &Queue{q: q} }

// Enqueue schedules delivery of the live code issued under id to the recipient.
func (q *Queue) Enqueue(ctx context.Context, id, to string, purpose Purpose) error {
	return outbox.Enqueue(ctx, q.q, Kind, nil, nil, Payload{ID: id, To: to, Purpose: purpose})
}

// CodeReader is the slice of auth.OTPStore the worker needs.
type CodeReader interface {
	Peek(ctx context.Context, id string) (string, error)
}

// Resolver is the slice of providers.Registry the worker needs.
type Resolver interface {
	OTP(ctx context.Context) (providers.OtpSender, error)
	Email(ctx context.Context) (providers.Emailer, error)
}

// codeTTL mirrors auth.OTPStore's 10-minute code lifetime: an event older than this is undeliverable.
const codeTTL = 10 * time.Minute

// Dispatcher delivers `otp.deliver` events. Retryable failures (provider down, Redis blip) return an
// error so the outbox backs off and retries; permanent ones (bad payload, code gone/expired) are
// logged and dropped (nil) so they don't loop.
type Dispatcher struct {
	codes       CodeReader
	providers   Resolver
	assetBase   string
	siteURL     string
	accountsURL string
	log         *slog.Logger
	now         func() time.Time
}

// NewDispatcher builds the OTP delivery dispatcher. assetBase/siteURL feed the designed OTP email
// templates (sprint 019 F4 · email 01 for admin sign-in, 19 for payout-account confirmation);
// accountsURL is the login front door the 01 "verify with one click" link targets (domains.md).
func NewDispatcher(codes CodeReader, pr Resolver, assetBase, siteURL, accountsURL string, log *slog.Logger) *Dispatcher {
	return &Dispatcher{codes: codes, providers: pr, assetBase: assetBase, siteURL: siteURL, accountsURL: accountsURL, log: log, now: time.Now}
}

// Dispatch implements outbox.Dispatcher for Kind.
func (d *Dispatcher) Dispatch(ctx context.Context, e outbox.Event) error {
	log := logging.FromContext(ctx, d.log)
	var p Payload
	if err := json.Unmarshal(e.Payload, &p); err != nil || p.ID == "" || p.To == "" {
		log.Warn("otp delivery: dropping malformed event", "event_id", e.EventID)
		return nil
	}
	if d.now().Sub(e.CreatedAt) > codeTTL {
		log.Warn("otp delivery: dropping expired event", "to", mask(p.To), "age", d.now().Sub(e.CreatedAt).String())
		return nil
	}
	code, err := d.codes.Peek(ctx, p.ID)
	if errors.Is(err, auth.ErrNoChallenge) {
		// Consumed (user already signed in via an earlier send) or expired: nothing left to deliver.
		log.Info("otp delivery: code no longer live, skipping", "to", mask(p.To))
		return nil
	}
	if err != nil {
		return fmt.Errorf("otp delivery: read code: %w", err)
	}
	if err := d.send(ctx, p, code); err != nil {
		return err
	}
	log.Info("otp delivered", "to", mask(p.To), "purpose", string(p.Purpose))
	return nil
}

func (d *Dispatcher) send(ctx context.Context, p Payload, code string) error {
	switch p.Purpose {
	case PurposeAdmin:
		em, err := d.providers.Email(ctx)
		if err != nil {
			return fmt.Errorf("otp delivery: resolve email provider: %w", err)
		}
		r, err := transactional.VerifyOTP(code, p.To, d.assetBase, d.siteURL, d.accountsURL)
		if err != nil {
			return fmt.Errorf("otp delivery: render admin verify: %w", err)
		}
		return em.SendEmail(ctx, providers.Email{To: []string{p.To}, Subject: "Your Servd admin sign-in code", HTML: r.HTML, Text: r.Text})
	case PurposePayoutAccount:
		em, err := d.providers.Email(ctx)
		if err != nil {
			return fmt.Errorf("otp delivery: resolve email provider: %w", err)
		}
		r, err := transactional.Render("19-payout-confirm-otp", transactional.PayoutConfirmOTPData{
			Common:         transactional.Common{AssetBase: d.assetBase, SiteURL: d.siteURL},
			RestaurantName: "your restaurant",
			Code:           code,
		})
		if err != nil {
			return fmt.Errorf("otp delivery: render payout-confirm: %w", err)
		}
		return em.SendEmail(ctx, providers.Email{To: []string{p.To}, Subject: r.Subject, HTML: r.HTML, Text: r.Text})
	default:
		sender, err := d.providers.OTP(ctx)
		if err != nil {
			return fmt.Errorf("otp delivery: resolve otp provider: %w", err)
		}
		return sender.SendOTP(ctx, providers.Recipient{Channel: "email", Address: p.To}, code)
	}
}

// Mux routes OTP events to the OTP dispatcher and everything else to the default (SSE) one.
type Mux struct {
	OTP     outbox.Dispatcher
	Default outbox.Dispatcher
}

// Dispatch implements outbox.Dispatcher.
func (m Mux) Dispatch(ctx context.Context, e outbox.Event) error {
	if e.Kind == Kind {
		return m.OTP.Dispatch(ctx, e)
	}
	return m.Default.Dispatch(ctx, e)
}

func mask(email string) string {
	at := strings.IndexByte(email, '@')
	if at <= 1 {
		return "***"
	}
	return email[:1] + "***" + email[at:]
}

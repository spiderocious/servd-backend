package transactional

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Mail is the minimal outgoing-email shape the sender needs. It mirrors providers.Email but is defined
// here so this package does not import providers (which would cycle: providers → transactional for the
// OTP body). A thin adapter in the composition root bridges providers.Emailer → Sender.
type Mail struct {
	To      []string
	Subject string
	HTML    string
	Text    string
}

// Sender puts one email on the wire. providers.Emailer satisfies a tiny adapter over this.
type Sender interface {
	Send(ctx context.Context, m Mail) error
	Name() string
}

// SenderResolver yields the active Sender (the provider registry, adapted).
type SenderResolver interface {
	ResolveEmailSender(ctx context.Context) (Sender, error)
}

// Kind is the outbox event kind for a transactional email send. A triggering action enqueues one of
// these in the SAME tx as its state change; the worker drains it here.
const Kind = "email.send"

// Envelope is the outbox payload for an email.send event. Data is the typed struct for EmailKind,
// JSON-marshalled; the dispatcher unmarshals it back into the right struct before rendering.
type Envelope struct {
	EmailKind string          `json:"emailKind"` // template stem, e.g. "10-payment-receipt"
	To        string          `json:"to"`        // recipient email
	DedupeKey string          `json:"dedupeKey"` // idempotency key; "" → derived from kind+recipient
	Data      json.RawMessage `json:"data"`      // the typed data struct, marshalled
}

// Build makes an Envelope for emailKind from its typed data + a stable dedupeKey. Marshalling the data
// here keeps the type check at the call site (data must be the matching struct).
func Build(emailKind string, to, dedupeKey string, data any) (Envelope, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return Envelope{}, fmt.Errorf("transactional: marshal %q data: %w", emailKind, err)
	}
	return Envelope{EmailKind: emailKind, To: to, DedupeKey: dedupeKey, Data: raw}, nil
}

// Enqueue writes an email.send outbox row in the caller's transaction. businessID may be nil
// (guest/admin). The dedupeKey in env makes an at-least-once redelivery a no-op.
func Enqueue(ctx context.Context, q db.DBTX, businessID *uuid.UUID, env Envelope) error {
	if env.DedupeKey == "" {
		env.DedupeKey = env.EmailKind + ":" + strings.ToLower(env.To)
	}
	return outbox.Enqueue(ctx, q, Kind, businessID, nil, env)
}

// Dispatcher implements outbox.Dispatcher for Kind. It is idempotent via transactional_email_log:
// claim the dedupe_key (insert-or-nothing) BEFORE sending; if already claimed+sent, skip.
type Dispatcher struct {
	pool *pgxpool.Pool
	q    *db.Queries
	em   SenderResolver
	cfg  Config
	log  *slog.Logger
}

// Config supplies the per-send Common fields the templates need (asset host + site URL) and the
// per-app base URLs email links target. A link MUST point at the app it belongs to — an owner
// "Go to dashboard" is OwnerURL, not SiteURL/owner (SiteURL is the marketing site). Auth / invite
// links go through AccountsURL (the login front door + cross-app handoff). See hosting/domains.md.
type Config struct {
	AssetBase string
	SiteURL   string // marketing site (help, privacy, pricing) — NOT an app host

	OwnerURL    string
	AccountsURL string
	AdminURL    string
	WaiterURL   string
	KitchenURL  string
	PartnerURL  string
	GuestURL    string
}

// Owner builds an absolute owner-app URL for a path like "/dashboard" or "dashboard".
func (c Config) Owner(path string) string { return join(c.OwnerURL, path) }

// Accounts builds an absolute accounts-app (login front door) URL. Use for sign-in, invite-accept,
// and anything that must authenticate before landing in an app.
func (c Config) Accounts(path string) string { return join(c.AccountsURL, path) }

// Partner builds an absolute partner-app URL.
func (c Config) Partner(path string) string { return join(c.PartnerURL, path) }

// join concatenates a base and a path, tolerating a missing/extra slash. A blank base falls back to
// the accounts host would be ideal but Config has no default here — callers pass a populated Config.
func join(base, path string) string {
	if base == "" {
		return path
	}
	if path == "" {
		return base
	}
	if path[0] != '/' {
		path = "/" + path
	}
	return base + path
}

// NewDispatcher builds the email.send handler.
func NewDispatcher(pool *pgxpool.Pool, em SenderResolver, cfg Config, log *slog.Logger) *Dispatcher {
	return &Dispatcher{pool: pool, q: db.New(pool), em: em, cfg: cfg, log: log}
}

// Dispatch handles one email.send event: claim → render → send → mark. At-least-once safe.
func (d *Dispatcher) Dispatch(ctx context.Context, e outbox.Event) error {
	if e.Kind != Kind {
		return nil // not ours (used standalone, not behind a Mux)
	}
	log := logging.FromContext(ctx, d.log)

	var env Envelope
	if err := json.Unmarshal(e.Payload, &env); err != nil {
		return fmt.Errorf("transactional dispatch: unmarshal envelope: %w", err)
	}
	if env.EmailKind == "" || env.To == "" {
		return fmt.Errorf("transactional dispatch: missing emailKind or recipient")
	}
	if env.DedupeKey == "" {
		env.DedupeKey = env.EmailKind + ":" + strings.ToLower(env.To)
	}

	// Idempotency: claim the dedupe_key. rows==0 means someone already claimed it; check its status.
	rows, err := d.q.ClaimTransactionalEmail(ctx, db.ClaimTransactionalEmailParams{
		EmailKind:     env.EmailKind,
		RecipientHash: hashRecipient(env.To),
		DedupeKey:     env.DedupeKey,
		BusinessID:    pgUUID(e.BusinessID),
	})
	if err != nil {
		return fmt.Errorf("transactional dispatch: claim: %w", err)
	}
	if rows == 0 {
		status, serr := d.q.GetTransactionalEmailStatus(ctx, env.DedupeKey)
		if serr == nil && status == "sent" {
			log.Info("transactional email already sent, skipping", "kind", env.EmailKind, "dedupe", env.DedupeKey)
			return nil
		}
		// a prior 'failed' row — fall through and retry the send.
	}

	// Render. Inject Common (asset host + site URL) into the data before rendering.
	data, err := decodeData(env.EmailKind, env.Data, d.cfg)
	if err != nil {
		_ = d.q.MarkTransactionalEmailFailed(ctx, db.MarkTransactionalEmailFailedParams{DedupeKey: env.DedupeKey, Error: strptr(err.Error())})
		return fmt.Errorf("transactional dispatch: decode data %q: %w", env.EmailKind, err)
	}
	msg, err := Render(env.EmailKind, data)
	if err != nil {
		_ = d.q.MarkTransactionalEmailFailed(ctx, db.MarkTransactionalEmailFailedParams{DedupeKey: env.DedupeKey, Error: strptr(err.Error())})
		return fmt.Errorf("transactional dispatch: render %q: %w", env.EmailKind, err)
	}

	em, err := d.em.ResolveEmailSender(ctx)
	if err != nil {
		return fmt.Errorf("transactional dispatch: resolve emailer: %w", err) // transient — retry next tick
	}
	if err := em.Send(ctx, Mail{To: []string{env.To}, Subject: msg.Subject, HTML: msg.HTML, Text: msg.Text}); err != nil {
		_ = d.q.MarkTransactionalEmailFailed(ctx, db.MarkTransactionalEmailFailedParams{DedupeKey: env.DedupeKey, Error: strptr(err.Error())})
		return fmt.Errorf("transactional dispatch: send %q: %w", env.EmailKind, err) // retry next tick
	}
	if err := d.q.MarkTransactionalEmailSent(ctx, db.MarkTransactionalEmailSentParams{DedupeKey: env.DedupeKey, ProviderMessageID: strptr("")}); err != nil {
		log.Error("transactional email sent but log update failed", "dedupe", env.DedupeKey, "err", err.Error())
	}
	log.Info("transactional email sent", "kind", env.EmailKind, "to", mask(env.To), "via", em.Name())
	return nil
}

// routingDispatcher handles email.send itself and forwards every other kind to next (the SSE/payout
// chain). This lets the worker keep a single Default dispatcher while adding email routing.
type routingDispatcher struct {
	email outbox.Dispatcher
	next  outbox.Dispatcher
}

// NewRoutingDispatcher wraps next so email.send events go to email and everything else to next.
func NewRoutingDispatcher(email, next outbox.Dispatcher) outbox.Dispatcher {
	return routingDispatcher{email: email, next: next}
}

func (r routingDispatcher) Dispatch(ctx context.Context, e outbox.Event) error {
	if e.Kind == Kind {
		return r.email.Dispatch(ctx, e)
	}
	return r.next.Dispatch(ctx, e)
}

func hashRecipient(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return hex.EncodeToString(sum[:])
}

func pgUUID(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{Valid: false}
	}
	return pgtype.UUID{Bytes: *id, Valid: true}
}

func strptr(s string) *string { return &s }

func mask(email string) string {
	at := strings.IndexByte(email, '@')
	if at <= 1 {
		return "***"
	}
	return email[:1] + "***" + email[at:]
}

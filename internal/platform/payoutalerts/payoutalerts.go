// Package payoutalerts emails a business's owners when a payout is requested, approved, sent or fails
// (C-08). It wraps the worker's outbox dispatcher: every event is forwarded to the next dispatcher
// first (so SSE — which drives the in-app toast — is never delayed or repeated by an email problem),
// then payout lifecycle events also send an email, if the business's "Payout alerts" switch is on.
// Email is best-effort: a provider failure is logged, never retried, so it can't re-fire the SSE event.
package payoutalerts

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/outbox"
	"servd/backend/internal/platform/providers"

	"github.com/jackc/pgx/v5/pgxpool"
)

// EmailResolver is the slice of the provider registry the dispatcher needs.
type EmailResolver interface {
	Email(ctx context.Context) (providers.Emailer, error)
}

// Dispatcher implements outbox.Dispatcher.
type Dispatcher struct {
	pool *pgxpool.Pool
	em   EmailResolver
	next outbox.Dispatcher
	log  *slog.Logger
}

// New wraps next with payout alert emails.
func New(pool *pgxpool.Pool, em EmailResolver, next outbox.Dispatcher, log *slog.Logger) *Dispatcher {
	return &Dispatcher{pool: pool, em: em, next: next, log: log}
}

type payload struct {
	PayoutID    string `json:"payoutId"`
	AmountMinor int64  `json:"amountMinor"`
	Currency    string `json:"currency"`
	Reason      string `json:"reason"`
}

// Subject + body per event kind. Kinds mirror payout.Event* (not imported: platform must not import modules).
func describe(kind string, amount string, reason string) (subject, body string, ok bool) {
	switch kind {
	case "payout.payout.requested":
		return "Payout requested: " + amount, "A payout of " + amount + " was requested and is waiting for approval.", true
	case "payout.payout.approved":
		return "Payout approved: " + amount, "A payout of " + amount + " was approved and is on its way to your bank.", true
	case "payout.payout.completed":
		return "Payout sent: " + amount, amount + " has been sent to your bank account.", true
	case "payout.payout.failed":
		b := "A payout of " + amount + " could not be completed. The money is back in your available balance."
		if reason != "" {
			b += " Reason: " + reason + "."
		}
		return "Payout failed: " + amount, b, true
	}
	return "", "", false
}

// Dispatch forwards to the next dispatcher, then (best-effort) emails owners for payout events.
func (d *Dispatcher) Dispatch(ctx context.Context, e outbox.Event) error {
	if err := d.next.Dispatch(ctx, e); err != nil {
		return err
	}
	if e.BusinessID == nil {
		return nil
	}
	var p payload
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return nil
	}
	amount := fmt.Sprintf("%.2f %s", float64(p.AmountMinor)/100, p.Currency)
	if p.Currency == string(money.NGN) {
		amount = fmt.Sprintf("₦%.2f", float64(p.AmountMinor)/100)
	}
	subject, body, ok := describe(e.Kind, amount, p.Reason)
	if !ok {
		return nil
	}
	log := logging.FromContext(ctx, d.log)
	// Owners' emails, only when the business hasn't switched payout alerts off (defaults ON).
	rows, err := d.pool.Query(ctx, `
		SELECT u.email
		FROM users u
		JOIN roles r ON r.id = u.role_id AND r.kind = 'owner'
		LEFT JOIN business_settings s ON s.business_id = u.business_id
		WHERE u.business_id = $1 AND u.status = 'active' AND u.email IS NOT NULL
		  AND COALESCE((s.settings ->> 'payoutAlerts')::boolean, true)`, *e.BusinessID)
	if err != nil {
		log.Warn("payout alert: owner lookup failed", "err", err.Error())
		return nil
	}
	defer rows.Close()
	var to []string
	for rows.Next() {
		var em string
		if err := rows.Scan(&em); err == nil && em != "" {
			to = append(to, em)
		}
	}
	if len(to) == 0 {
		return nil
	}
	sender, err := d.em.Email(ctx)
	if err != nil {
		log.Warn("payout alert: no email provider", "err", err.Error())
		return nil
	}
	if err := sender.SendEmail(ctx, providers.Email{To: to, Subject: subject, Text: body + "\n\nOpen Finance in Servd to see the details."}); err != nil {
		log.Warn("payout alert: send failed", "kind", e.Kind, "err", err.Error())
		return nil
	}
	log.Info("payout alert emailed", "kind", e.Kind, "recipients", len(to))
	return nil
}

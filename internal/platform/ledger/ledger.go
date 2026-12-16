// Package ledger is the double-entry posting engine (RFC §3f.ii, §6d): the one place money moves.
// Every post is a balanced journal — its lines sum to exactly zero — written with an idempotency
// key and a typed kind. No balance is ever UPDATEd; a balance is the SUM over an account's lines.
//
// The invariant is enforced BEFORE any write: Post rejects an unbalanced spec with ErrUnbalanced,
// so a non-zero servd_ledger_imbalance gauge can only ever mean data corruption, never a code path
// that forgot to balance. Post is idempotent on (business, idempotency_key): a retried capture or
// payout returns the already-written journal and writes nothing new.
//
// Post runs inside a caller-supplied pgx.Tx so the journal commits atomically with the state change
// it accompanies (order→paid, payment→successful): either both land or neither does.
package ledger

import (
	"context"
	"errors"
	"fmt"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Account kinds (RFC §6d.ii). These are the ledger_accounts.kind CHECK values.
const (
	AccountReceivable  = "receivable"
	AccountAvailable   = "available"
	AccountPending     = "pending"
	AccountTaxHeld     = "tax_held"
	AccountPlatformFee = "platform_fee"
	AccountCash        = "cash"
	AccountPayout      = "payout"
)

// Journal kinds (RFC §3f.ii). ledger_journals.kind CHECK values.
const (
	KindOrderCapture       = "order_capture"
	KindRefund             = "refund"
	KindPayout             = "payout"
	KindSubscriptionCharge = "subscription_charge"
	KindFee                = "fee"
	KindReversal           = "reversal"
	KindCash               = "cash"
	KindAdjustment         = "adjustment"
)

const (
	dirDebit  = "debit"
	dirCredit = "credit"
)

var (
	// ErrUnbalanced means a spec's debits ≠ credits — rejected before any write.
	ErrUnbalanced = errors.New("ledger: journal is not balanced")
	// ErrNoLines means a spec had fewer than two lines (a post needs at least a debit and a credit).
	ErrNoLines = errors.New("ledger: a journal needs at least two lines")
	// ErrCurrencyMix means lines carried more than one currency.
	ErrCurrencyMix = errors.New("ledger: a journal cannot mix currencies")
)

// Entry is one line of a post: move Amount on the business's account of AccountKind, in Direction.
type Entry struct {
	AccountKind string
	Direction   string // dirDebit | dirCredit
	Amount      money.Money
}

// Debit builds a debit entry. Credit builds a credit entry. Debits grow receivable/cash/payout;
// credits grow available/tax_held/platform_fee — the caller composes a balanced set.
func Debit(accountKind string, amt money.Money) Entry  { return Entry{accountKind, dirDebit, amt} }
func Credit(accountKind string, amt money.Money) Entry { return Entry{accountKind, dirCredit, amt} }

// Spec is one balanced post to write.
type Spec struct {
	BusinessID     uuid.UUID
	Kind           string
	IdempotencyKey string
	Memo           string
	OrderID        *uuid.UUID
	PaymentID      *uuid.UUID
	Lines          []Entry
}

// Posted is the result of a successful (or idempotent-replay) post.
type Posted struct {
	JournalID uuid.UUID
	Replayed  bool // true when the idempotency key already existed — nothing new was written
}

// Post writes the balanced journal inside tx. It is idempotent on (BusinessID, IdempotencyKey):
// a key that already exists returns that journal with Replayed=true and writes nothing. The balance
// assertion runs first, so an unbalanced spec never reaches the database.
func Post(ctx context.Context, tx pgx.Tx, spec Spec) (Posted, error) {
	if err := assertBalanced(spec); err != nil {
		return Posted{}, err
	}
	q := db.New(tx)

	// idempotency: a prior post with this key wins, untouched.
	if existing, err := q.GetJournalByKey(ctx, db.GetJournalByKeyParams{
		BusinessID: spec.BusinessID, IdempotencyKey: spec.IdempotencyKey,
	}); err == nil {
		return Posted{JournalID: existing.ID, Replayed: true}, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return Posted{}, fmt.Errorf("ledger: check idempotency: %w", err)
	}

	currency := string(spec.Lines[0].Amount.Currency())
	j, err := q.CreateJournal(ctx, db.CreateJournalParams{
		BusinessID: spec.BusinessID, Kind: spec.Kind, IdempotencyKey: spec.IdempotencyKey,
		Currency: currency, Memo: optStr(spec.Memo), OrderID: optUUID(spec.OrderID), PaymentID: optUUID(spec.PaymentID),
	})
	if err != nil {
		return Posted{}, fmt.Errorf("ledger: create journal: %w", err)
	}

	for _, e := range spec.Lines {
		acct, err := q.EnsureAccount(ctx, db.EnsureAccountParams{
			BusinessID: spec.BusinessID, Kind: e.AccountKind, Currency: string(e.Amount.Currency()),
		})
		if err != nil {
			return Posted{}, fmt.Errorf("ledger: ensure account %s: %w", e.AccountKind, err)
		}
		if _, err := q.CreateLine(ctx, db.CreateLineParams{
			JournalID: j.ID, AccountID: acct.ID, Direction: e.Direction, AmountMinor: e.Amount.Amount(),
		}); err != nil {
			return Posted{}, fmt.Errorf("ledger: create line: %w", err)
		}
	}
	return Posted{JournalID: j.ID, Replayed: false}, nil
}

// assertBalanced enforces: ≥2 lines, one currency, positive amounts, debits == credits. This is the
// invariant — checked before any row is written (RFC §6d.iii "balanced assertion before write").
func assertBalanced(spec Spec) error {
	if len(spec.Lines) < 2 {
		return ErrNoLines
	}
	cur := spec.Lines[0].Amount.Currency()
	var debit, credit int64
	for _, e := range spec.Lines {
		if e.Amount.Currency() != cur {
			return ErrCurrencyMix
		}
		if e.Amount.Amount() <= 0 {
			return fmt.Errorf("ledger: line amount must be positive, got %d", e.Amount.Amount())
		}
		switch e.Direction {
		case dirDebit:
			debit += e.Amount.Amount()
		case dirCredit:
			credit += e.Amount.Amount()
		default:
			return fmt.Errorf("ledger: bad direction %q", e.Direction)
		}
	}
	if debit != credit {
		return fmt.Errorf("%w: debits %d != credits %d", ErrUnbalanced, debit, credit)
	}
	return nil
}

func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

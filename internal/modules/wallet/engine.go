package wallet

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

// Engine is the posting core — the one place money moves (folded from platform/ledger). It is kept
// dependency-free beyond pgx/sqlc/money so wallet stays the lowest money layer: nothing domain-specific
// flows into it. Callers get it via the module (New), or construct it directly in the worker.
type Engine struct{}

// NewEngine builds the stateless posting engine. The queries always run through the caller-supplied
// tx (db.New(tx)), so the engine holds no pool.
func NewEngine() *Engine { return &Engine{} }

// Ensure gets-or-creates a wallet for (owner, kind, currency) inside tx, minting its account number on
// first create. A platform owner (owner.ID == uuid.Nil) resolves the singleton; a concrete owner
// resolves/creates its own wallet. The platform singletons are seeded by migration, so Ensure of a
// platform kind normally just reads; a business wallet is minted on first use.
func (e *Engine) Ensure(ctx context.Context, tx pgx.Tx, owner Owner, kind string, cur money.Currency) (db.Wallet, error) {
	q := db.New(tx)
	if owner.IsPlatform() {
		w, err := q.GetPlatformWallet(ctx, db.GetPlatformWalletParams{Kind: kind, Currency: string(cur)})
		if err == nil {
			return w, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return db.Wallet{}, fmt.Errorf("wallet: get platform wallet %s: %w", kind, err)
		}
		// Not seeded (an unexpected platform kind) — mint it so a post never fails for a missing pot.
		return e.insert(ctx, q, owner, kind, cur)
	}

	w, err := q.GetBusinessWallet(ctx, db.GetBusinessWalletParams{
		OwnerType: owner.Type, OwnerID: ownerIDArg(owner), Kind: kind, Currency: string(cur),
	})
	if err == nil {
		return w, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return db.Wallet{}, fmt.Errorf("wallet: get %s wallet %s: %w", owner.Type, kind, err)
	}
	// First use of this pot. Two transactions creating it at once used to collide on the UNIQUE index, which
	// aborts the whole transaction (so the "re-read" below could never run) and the caller saw a spurious
	// failure — the first concurrent payments of a new restaurant. Serialise the creation per (owner, kind,
	// currency) with a transaction-scoped advisory lock, then look again before inserting. QA 2026-12-31.
	if _, lerr := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", "wallet:"+owner.Type+":"+owner.ID.String()+":"+kind+":"+string(cur)); lerr != nil {
		return db.Wallet{}, fmt.Errorf("wallet: lock %s wallet %s: %w", owner.Type, kind, lerr)
	}
	if w, err = q.GetBusinessWallet(ctx, db.GetBusinessWalletParams{
		OwnerType: owner.Type, OwnerID: ownerIDArg(owner), Kind: kind, Currency: string(cur),
	}); err == nil {
		return w, nil
	}
	return e.insert(ctx, q, owner, kind, cur)
}

// insert mints a fresh wallet (account number from the shared sequence). A UNIQUE race (two concurrent
// Ensures of the same owner+kind) is resolved by re-reading the existing row.
func (e *Engine) insert(ctx context.Context, q *db.Queries, owner Owner, kind string, cur money.Currency) (db.Wallet, error) {
	seq, err := q.NextWalletAccountSeq(ctx)
	if err != nil {
		return db.Wallet{}, fmt.Errorf("wallet: next account seq: %w", err)
	}
	acctNo := AccountNo(bandFor(owner.Type, kind), seq)
	var ownerID pgtype.UUID
	if !owner.IsPlatform() {
		ownerID = pgtype.UUID{Bytes: owner.ID, Valid: true}
	}
	w, err := q.InsertWallet(ctx, db.InsertWalletParams{
		OwnerType: owner.Type, OwnerID: ownerID, Kind: kind, Type: typeForKind(kind),
		Currency: string(cur), ServdAccountNo: acctNo,
		Scheme: "{}", Limits: "{}", Metadata: "{}",
	})
	if err == nil {
		return w, nil
	}
	// A concurrent insert won the UNIQUE — re-read.
	if owner.IsPlatform() {
		if ex, e2 := q.GetPlatformWallet(ctx, db.GetPlatformWalletParams{Kind: kind, Currency: string(cur)}); e2 == nil {
			return ex, nil
		}
	} else if ex, e2 := q.GetBusinessWallet(ctx, db.GetBusinessWalletParams{
		OwnerType: owner.Type, OwnerID: ownerIDArg(owner), Kind: kind, Currency: string(cur),
	}); e2 == nil {
		return ex, nil
	}
	return db.Wallet{}, fmt.Errorf("wallet: insert %s/%s: %w", owner.Type, kind, err)
}

// Post writes the balanced journal inside tx (sprint 015 §7). It:
//  1. asserts the invariant (≥2 lines, one currency, positive, balanced) BEFORE any write;
//  2. is idempotent on the journal key (business-scoped when BusinessID is set, platform-scoped
//     otherwise) — a replay returns the prior journal, writes nothing;
//  3. ensures each line's wallet (minting + account number on first use), rejecting a frozen wallet;
//  4. guards overdraw: a debit that would drive a non-external, non-allow_negative wallet below zero
//     is rejected with ErrOverdraw. The per-wallet advisory lock the caller takes (LockWallet) makes
//     this safe under concurrency; without a lock it still catches the single-writer case.
func (e *Engine) Post(ctx context.Context, tx pgx.Tx, spec Spec) (Posted, error) {
	if err := assertBalanced(spec); err != nil {
		return Posted{}, err
	}
	q := db.New(tx)

	// idempotency — a prior post with this key wins, untouched.
	if spec.BusinessID != uuid.Nil {
		if ex, err := q.GetWalletJournalByBizKey(ctx, db.GetWalletJournalByBizKeyParams{
			BusinessID: pgtype.UUID{Bytes: spec.BusinessID, Valid: true}, IdempotencyKey: spec.IdempotencyKey,
		}); err == nil {
			return Posted{JournalID: ex.ID, Replayed: true}, nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return Posted{}, fmt.Errorf("wallet: idempotency check: %w", err)
		}
	} else {
		if ex, err := q.GetWalletJournalByPlatformKey(ctx, spec.IdempotencyKey); err == nil {
			return Posted{JournalID: ex.ID, Replayed: true}, nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return Posted{}, fmt.Errorf("wallet: idempotency check: %w", err)
		}
	}

	currency := string(spec.Lines[0].Amount.Currency())
	j, err := q.CreateWalletJournal(ctx, db.CreateWalletJournalParams{
		BusinessID:     optUUID(spec.BusinessID),
		Kind:           spec.Kind,
		IdempotencyKey: spec.IdempotencyKey,
		Currency:       currency,
		Memo:           optStr(spec.Memo),
		OrderID:        ptrUUID(spec.OrderID),
		PaymentID:      ptrUUID(spec.PaymentID),
	})
	if err != nil {
		return Posted{}, fmt.Errorf("wallet: create journal: %w", err)
	}

	for _, ln := range spec.Lines {
		w, err := e.Ensure(ctx, tx, ln.Owner, ln.Kind, ln.Amount.Currency())
		if err != nil {
			return Posted{}, err
		}
		if w.Status == "frozen" {
			return Posted{}, fmt.Errorf("%w: %s/%s", ErrWalletFrozen, ln.Owner.Type, ln.Kind)
		}
		// Overdraw guard: only a DEBIT can reduce a credit-grown spendable balance below zero. We check
		// the post-debit balance for guarded wallets. external + allow_negative wallets skip the check.
		if ln.Direction == dirDebit && !allowsNegative(w, ln.Kind) {
			bal, err := q.WalletBalanceMinorInTx(ctx, w.ID) // signed, debit-positive
			if err != nil {
				return Posted{}, fmt.Errorf("wallet: balance for overdraw check: %w", err)
			}
			// spendable = -signed (credit-grown). After this debit spendable drops by the amount.
			spendable := -bal
			if spendable-ln.Amount.Amount() < 0 {
				return Posted{}, fmt.Errorf("%w: %s/%s spendable=%d debit=%d",
					ErrOverdraw, ln.Owner.Type, ln.Kind, spendable, ln.Amount.Amount())
			}
		}
		if _, err := q.CreateWalletLine(ctx, db.CreateWalletLineParams{
			JournalID: j.ID, WalletID: w.ID, Direction: ln.Direction, AmountMinor: ln.Amount.Amount(),
		}); err != nil {
			return Posted{}, fmt.Errorf("wallet: create line: %w", err)
		}
	}
	return Posted{JournalID: j.ID, Replayed: false}, nil
}

// allowsNegative reports whether a wallet is exempt from the overdraw guard. The guard protects
// CREDIT-NORMAL spendable wallets (available, pending, the platform income/clearing wallets) from being
// driven below zero by a debit — its spendable = -signed_balance maths assumes credit-normal.
//
// Two kinds of wallet are NOT credit-normal and must be exempt, or a legitimate debit wrongly reads as
// an overdraw:
//   - external — the boundary to the outside world; money enters the books by debiting it (card/transfer
//     capture, payout-sent), so it is debit-normal and unbounded.
//   - cash — the staff cash drawer is a debit-normal ASSET: a cash sale debits it as physical cash comes
//     in (RFC §3b: Debit cash / Credit available+fee+vat). Guarding it would reject every cash sale,
//     because the drawer starts empty and the guard treats the incoming debit as spending zero.
//
// Any wallet whose scheme opts in (platform_funding, external seeds carry allow_negative) is also exempt.
// Checked by kind + type so an un-ensured wallet never gets wrongly guarded.
func allowsNegative(w db.Wallet, kind string) bool {
	if kind == KindExternal || w.Type == TypeExternal {
		return true
	}
	if kind == KindCash || w.Type == TypeCash {
		return true
	}
	// scheme.allow_negative (the seed sets it on platform_funding + external).
	return schemeBool(w.Scheme, "allow_negative")
}

// ownerIDArg maps a concrete (non-platform) owner's id to the nullable pgtype.UUID the sqlc params
// expect. Only called for business/branch owners (platform reads use the dedicated singleton query).
func ownerIDArg(owner Owner) pgtype.UUID {
	return pgtype.UUID{Bytes: owner.ID, Valid: true}
}

func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
func optUUID(id uuid.UUID) pgtype.UUID {
	if id == uuid.Nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: id, Valid: true}
}
func ptrUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

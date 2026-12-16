//go:build integration

// Ledger integration tests prove the posting engine against a live Postgres: a balanced post writes
// a journal + its lines, a repeated idempotency key replays without a second post, balances compute
// as SUM-over-lines, and the global imbalance count stays 0. Behind the `integration` tag.
package ledger

import (
	"context"
	"testing"

	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

func seedBiz(t *testing.T, h *testinfra.Harness) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := h.Pool.QueryRow(context.Background(),
		`INSERT INTO businesses (name, slug) VALUES ('Ledger Diner','ledger-diner') RETURNING id`).Scan(&id); err != nil {
		t.Fatalf("seed business: %v", err)
	}
	return id
}

func TestIntegration_Post_BalancedSale_AndBalances(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()

	gross := money.New(100000, money.NGN) // ₦1000
	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	posted, err := Post(ctx, tx, Spec{
		BusinessID: biz, Kind: KindOrderCapture, IdempotencyKey: "cap-1",
		Lines: []Entry{
			Debit(AccountReceivable, gross),
			Credit(AccountAvailable, money.New(97000, money.NGN)),
			Credit(AccountPlatformFee, money.New(3000, money.NGN)),
		},
	})
	if err != nil {
		t.Fatalf("post failed: %v", err)
	}
	if posted.Replayed {
		t.Fatalf("first post should not be a replay")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	r := NewReader(h.Pool)
	bals, err := r.Balances(ctx, biz)
	if err != nil {
		t.Fatalf("balances: %v", err)
	}
	// receivable debit-grown = +100000; available credit-grown = -97000; fee = -3000.
	if bals[AccountReceivable] != 100000 || bals[AccountAvailable] != -97000 || bals[AccountPlatformFee] != -3000 {
		t.Fatalf("balances wrong: %+v", bals)
	}
	avail, _ := r.Available(ctx, biz, money.NGN)
	if avail.Amount() != 97000 {
		t.Fatalf("available = %d, want 97000", avail.Amount())
	}
	// the ledger is balanced.
	if n, _ := r.ImbalanceCount(ctx); n != 0 {
		t.Fatalf("imbalance = %d, want 0", n)
	}
}

func TestIntegration_Post_IdempotentReplay(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()

	spec := Spec{
		BusinessID: biz, Kind: KindCash, IdempotencyKey: "same-key",
		Lines: []Entry{Debit(AccountCash, money.New(5000, money.NGN)), Credit(AccountAvailable, money.New(5000, money.NGN))},
	}
	// first post
	tx1, _ := h.Pool.Begin(ctx)
	p1, err := Post(ctx, tx1, spec)
	if err != nil {
		t.Fatalf("first post: %v", err)
	}
	tx1.Commit(ctx)

	// second post, same key → replay, no new journal
	tx2, _ := h.Pool.Begin(ctx)
	p2, err := Post(ctx, tx2, spec)
	if err != nil {
		t.Fatalf("second post: %v", err)
	}
	tx2.Commit(ctx)

	if !p2.Replayed || p1.JournalID != p2.JournalID {
		t.Fatalf("expected replay of same journal: p1=%v p2=%v", p1, p2)
	}
	var journalCount int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM ledger_journals WHERE business_id=$1`, biz).Scan(&journalCount)
	if journalCount != 1 {
		t.Fatalf("expected exactly one journal, got %d", journalCount)
	}
}

func TestIntegration_Post_UnbalancedNeverWrites(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()

	tx, _ := h.Pool.Begin(ctx)
	_, err := Post(ctx, tx, Spec{
		BusinessID: biz, Kind: KindAdjustment, IdempotencyKey: "bad",
		Lines: []Entry{Debit(AccountReceivable, money.New(1000, money.NGN)), Credit(AccountAvailable, money.New(999, money.NGN))},
	})
	tx.Rollback(ctx)
	if err == nil {
		t.Fatalf("expected an unbalanced error")
	}
	var journalCount int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM ledger_journals`).Scan(&journalCount)
	if journalCount != 0 {
		t.Fatalf("unbalanced spec must write nothing, got %d journals", journalCount)
	}
}

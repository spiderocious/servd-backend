//go:build integration

// Wallet integration tests prove the posting engine + reader against a live Postgres (sprint 015):
// cross-owner balanced posts, idempotent replay, the overdraw guard, account-number persistence, the
// settlement sweep, a full sale→settle→payout lifecycle, and the imbalance invariant (always 0). Behind
// the `integration` tag so plain `go test` stays DB-free.
package wallet

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// testLog is a no-op logger for the sweeper (mirrors payment/payout integration tests).
func testLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func seedBiz(t *testing.T, h *testinfra.Harness) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := h.Pool.QueryRow(context.Background(),
		`INSERT INTO businesses (name, slug) VALUES ('Wallet Diner','wallet-diner-`+uuid.NewString()[:8]+`') RETURNING id`).Scan(&id); err != nil {
		t.Fatalf("seed business: %v", err)
	}
	return id
}

func ngn(n int64) money.Money { return money.New(n, money.NGN) }

// post runs one Spec in its own committed tx and fails the test on error.
func post(t *testing.T, h *testinfra.Harness, spec Spec) Posted {
	t.Helper()
	ctx := context.Background()
	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewEngine().Post(ctx, tx, spec)
	if err != nil {
		tx.Rollback(ctx)
		t.Fatalf("post failed: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return p
}

// A CARD SALE spans a business + the platform in one balanced journal; every wallet lands where it
// should and the ledger stays balanced.
func TestIntegration_CardSale_CrossOwnerBalances(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()
	b := Business(biz)
	plat := Platform()

	// gross 100000, fee 3000 (3%), vat 7500, net 89500.
	post(t, h, Spec{
		BusinessID: biz, Kind: JKindOrderCapture, IdempotencyKey: "cap-1",
		Lines: []Entry{
			Debit(plat, KindExternal, ngn(100000)),
			Credit(plat, KindProviderClearing, ngn(100000)),
			Debit(plat, KindProviderClearing, ngn(100000)),
			Credit(b, KindPending, ngn(89500)),
			Credit(plat, KindFeeRevenue, ngn(3000)),
			Credit(plat, KindTaxHeld, ngn(7500)),
		},
	})

	r := NewReader(h.Pool)
	// business pending = 89500, available = 0.
	if got, _ := r.Pending(ctx, biz, money.NGN); got.Amount() != 89500 {
		t.Fatalf("pending = %d, want 89500", got.Amount())
	}
	if got, _ := r.Available(ctx, biz, money.NGN); got.Amount() != 0 {
		t.Fatalf("available should be 0 after a card sale, got %d", got.Amount())
	}
	// Servd fee_revenue = 3000, tax_held = 7500 (positive spendable).
	if got, _ := r.OwnerBalance(ctx, plat, KindFeeRevenue, money.NGN); got.Amount() != 3000 {
		t.Fatalf("fee_revenue = %d, want 3000", got.Amount())
	}
	if got, _ := r.OwnerBalance(ctx, plat, KindTaxHeld, money.NGN); got.Amount() != 7500 {
		t.Fatalf("tax_held = %d, want 7500", got.Amount())
	}
	if n, _ := r.ImbalanceCount(ctx); n != 0 {
		t.Fatalf("imbalance = %d, want 0", n)
	}
}

// A repeated idempotency key replays the prior journal and writes NOTHING new.
func TestIntegration_IdempotentReplay(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()
	spec := Spec{
		BusinessID: biz, Kind: JKindCash, IdempotencyKey: "same-key",
		Lines: []Entry{Debit(Business(biz), KindCash, ngn(5000)), Credit(Business(biz), KindAvailable, ngn(5000))},
	}
	p1 := post(t, h, spec)
	// second post, same key → replay
	tx, _ := h.Pool.Begin(ctx)
	p2, err := NewEngine().Post(ctx, tx, spec)
	if err != nil {
		t.Fatal(err)
	}
	tx.Commit(ctx)
	if !p2.Replayed || p1.JournalID != p2.JournalID {
		t.Fatalf("expected replay of same journal: p1=%v p2=%v", p1, p2)
	}
	var n int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM journals WHERE business_id=$1`, biz).Scan(&n)
	if n != 1 {
		t.Fatalf("expected exactly one journal, got %d", n)
	}
}

// An unbalanced spec writes NOTHING (the invariant holds before any row).
func TestIntegration_UnbalancedNeverWrites(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()
	tx, _ := h.Pool.Begin(ctx)
	_, err := NewEngine().Post(ctx, tx, Spec{
		BusinessID: biz, Kind: JKindAdjustment, IdempotencyKey: "bad",
		Lines: []Entry{Debit(Platform(), KindExternal, ngn(1000)), Credit(Business(biz), KindAvailable, ngn(999))},
	})
	tx.Rollback(ctx)
	if err == nil {
		t.Fatal("expected an unbalanced error")
	}
	var n int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM journals`).Scan(&n)
	if n != 0 {
		t.Fatalf("unbalanced spec must write nothing, got %d journals", n)
	}
}

// The OVERDRAW guard: a debit can't drive a business available below zero.
func TestIntegration_OverdrawGuard(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()
	// seed 5000 into available (cash sale)
	post(t, h, Spec{
		BusinessID: biz, Kind: JKindCash, IdempotencyKey: "seed",
		Lines: []Entry{Debit(Business(biz), KindCash, ngn(5000)), Credit(Business(biz), KindAvailable, ngn(5000))},
	})
	// try to withdraw 6000 (available → payout_clearing): must be rejected, nothing written.
	tx, _ := h.Pool.Begin(ctx)
	_, err := NewEngine().Post(ctx, tx, Spec{
		BusinessID: biz, Kind: JKindPayout, IdempotencyKey: "overdraw",
		Lines: []Entry{Debit(Business(biz), KindAvailable, ngn(6000)), Credit(Platform(), KindPayoutClearing, ngn(6000))},
	})
	tx.Rollback(ctx)
	if err == nil {
		t.Fatal("expected an overdraw error")
	}
	// available still 5000.
	if got, _ := NewReader(h.Pool).Available(ctx, biz, money.NGN); got.Amount() != 5000 {
		t.Fatalf("available after rejected overdraw = %d, want 5000", got.Amount())
	}
}

// A frozen wallet rejects a post that touches it.
func TestIntegration_FrozenWalletRejected(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()
	// create the available wallet, then freeze it
	post(t, h, Spec{
		BusinessID: biz, Kind: JKindCash, IdempotencyKey: "seed",
		Lines: []Entry{Debit(Business(biz), KindCash, ngn(5000)), Credit(Business(biz), KindAvailable, ngn(5000))},
	})
	if _, err := h.Pool.Exec(ctx, `UPDATE wallets SET status='frozen' WHERE owner_type='business' AND owner_id=$1 AND kind='available'`, biz); err != nil {
		t.Fatal(err)
	}
	tx, _ := h.Pool.Begin(ctx)
	_, err := NewEngine().Post(ctx, tx, Spec{
		BusinessID: biz, Kind: JKindCash, IdempotencyKey: "after-freeze",
		Lines: []Entry{Debit(Business(biz), KindCash, ngn(1000)), Credit(Business(biz), KindAvailable, ngn(1000))},
	})
	tx.Rollback(ctx)
	if err == nil {
		t.Fatal("expected a frozen-wallet rejection")
	}
}

// Account numbers persist, are band-correct, Luhn-valid and unique — ByAccountNo round-trips.
func TestIntegration_AccountNumbersMinted(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()
	post(t, h, Spec{
		BusinessID: biz, Kind: JKindCash, IdempotencyKey: "seed",
		Lines: []Entry{Debit(Business(biz), KindCash, ngn(5000)), Credit(Business(biz), KindAvailable, ngn(5000))},
	})
	var acctNo string
	if err := h.Pool.QueryRow(ctx, `SELECT servd_account_no FROM wallets WHERE owner_type='business' AND owner_id=$1 AND kind='available'`, biz).Scan(&acctNo); err != nil {
		t.Fatal(err)
	}
	if !Verify(acctNo) {
		t.Fatalf("minted account number %q is not Luhn-valid", acctNo)
	}
	if Band(acctNo) != "1" {
		t.Fatalf("business available band = %q, want 1", Band(acctNo))
	}
	// the platform seeds are present + valid
	for _, seed := range []string{"9000000019", "9000000068"} {
		var n int
		h.Pool.QueryRow(ctx, `SELECT count(*) FROM wallets WHERE servd_account_no=$1`, seed).Scan(&n)
		if n != 1 {
			t.Fatalf("platform seed %s should exist exactly once, got %d", seed, n)
		}
	}
}

// The SETTLEMENT SWEEP clears matured pending → available, exactly once, and never double-moves.
func TestIntegration_SettlementSweep(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()

	// A card sale puts 89500 in pending. Back-date the journal so it is already "matured".
	post(t, h, Spec{
		BusinessID: biz, Kind: JKindOrderCapture, IdempotencyKey: "cap",
		Lines: []Entry{
			Debit(Platform(), KindExternal, ngn(100000)),
			Credit(Platform(), KindProviderClearing, ngn(100000)),
			Debit(Platform(), KindProviderClearing, ngn(100000)),
			Credit(Business(biz), KindPending, ngn(89500)),
			Credit(Platform(), KindFeeRevenue, ngn(3000)),
			Credit(Platform(), KindTaxHeld, ngn(7500)),
		},
	})
	if _, err := h.Pool.Exec(ctx, `UPDATE journals SET created_at = now() - interval '48 hours' WHERE business_id=$1 AND kind='order_capture'`, biz); err != nil {
		t.Fatal(err)
	}

	sw := NewSweeper(h.Pool, 24*time.Hour, testLog())
	n, err := sw.RunSweep(ctx, 100)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected 1 wallet swept, got %d", n)
	}
	r := NewReader(h.Pool)
	if got, _ := r.Pending(ctx, biz, money.NGN); got.Amount() != 0 {
		t.Fatalf("pending after sweep = %d, want 0", got.Amount())
	}
	if got, _ := r.Available(ctx, biz, money.NGN); got.Amount() != 89500 {
		t.Fatalf("available after sweep = %d, want 89500", got.Amount())
	}
	// A second sweep moves nothing (no double-move).
	n2, _ := sw.RunSweep(ctx, 100)
	if n2 != 0 {
		t.Fatalf("second sweep should move nothing, swept %d", n2)
	}
	if im, _ := r.ImbalanceCount(ctx); im != 0 {
		t.Fatalf("imbalance after sweep = %d, want 0", im)
	}
}

// A FULL LIFECYCLE: card sale → settle → payout (two legs). Available ends at 0, every platform wallet
// nets correctly, the books stay balanced.
func TestIntegration_FullLifecycle(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()
	b := Business(biz)
	plat := Platform()

	// sale: net 89500 → pending
	post(t, h, Spec{
		BusinessID: biz, Kind: JKindOrderCapture, IdempotencyKey: "cap",
		Lines: []Entry{
			Debit(plat, KindExternal, ngn(100000)),
			Credit(plat, KindProviderClearing, ngn(100000)),
			Debit(plat, KindProviderClearing, ngn(100000)),
			Credit(b, KindPending, ngn(89500)),
			Credit(plat, KindFeeRevenue, ngn(3000)),
			Credit(plat, KindTaxHeld, ngn(7500)),
		},
	})
	// settle: pending → available
	post(t, h, Spec{
		BusinessID: biz, Kind: JKindSettlement, IdempotencyKey: "settle",
		Lines: []Entry{Debit(b, KindPending, ngn(89500)), Credit(b, KindAvailable, ngn(89500))},
	})
	// payout hold: available → payout_clearing
	post(t, h, Spec{
		BusinessID: biz, Kind: JKindPayout, IdempotencyKey: "hold",
		Lines: []Entry{Debit(b, KindAvailable, ngn(89500)), Credit(plat, KindPayoutClearing, ngn(89500))},
	})
	// payout sent: payout_clearing → external
	post(t, h, Spec{
		BusinessID: biz, Kind: JKindPayout, IdempotencyKey: "sent",
		Lines: []Entry{Debit(plat, KindPayoutClearing, ngn(89500)), Credit(plat, KindExternal, ngn(89500))},
	})

	r := NewReader(h.Pool)
	if got, _ := r.Available(ctx, biz, money.NGN); got.Amount() != 0 {
		t.Fatalf("available after full payout = %d, want 0", got.Amount())
	}
	if got, _ := r.Pending(ctx, biz, money.NGN); got.Amount() != 0 {
		t.Fatalf("pending after full lifecycle = %d, want 0", got.Amount())
	}
	// payout_clearing nets to 0 (held then sent).
	if got, _ := r.OwnerBalance(ctx, plat, KindPayoutClearing, money.NGN); got.Amount() != 0 {
		t.Fatalf("payout_clearing = %d, want 0", got.Amount())
	}
	// Servd kept its fee + VAT.
	if got, _ := r.OwnerBalance(ctx, plat, KindFeeRevenue, money.NGN); got.Amount() != 3000 {
		t.Fatalf("fee_revenue = %d, want 3000", got.Amount())
	}
	if got, _ := r.OwnerBalance(ctx, plat, KindTaxHeld, money.NGN); got.Amount() != 7500 {
		t.Fatalf("tax_held = %d, want 7500", got.Amount())
	}
	if im, _ := r.ImbalanceCount(ctx); im != 0 {
		t.Fatalf("imbalance after full lifecycle = %d, want 0", im)
	}
}

// Concurrency: two simultaneous holds on the same available wallet, each fitting alone but not
// together, must NOT both succeed — the advisory lock + overdraw guard serialise them.
func TestIntegration_ConcurrentHoldsCantOverdraw(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()
	// seed 100 available
	post(t, h, Spec{
		BusinessID: biz, Kind: JKindCash, IdempotencyKey: "seed",
		Lines: []Entry{Debit(Business(biz), KindCash, ngn(100)), Credit(Business(biz), KindAvailable, ngn(100))},
	})

	// Two goroutines each try to debit 70 (fits alone; together = 140 > 100). Each takes the wallet
	// lock, reads available in-tx, then posts the debit — exactly the payout hold pattern.
	hold := func() error {
		tx, err := h.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := Lock(ctx, tx, lockKeyWallet(t, h, biz)); err != nil {
			return err
		}
		_, err = NewEngine().Post(ctx, tx, Spec{
			BusinessID: biz, Kind: JKindPayout, IdempotencyKey: "hold-" + uuid.NewString(),
			Lines: []Entry{Debit(Business(biz), KindAvailable, ngn(70)), Credit(Platform(), KindPayoutClearing, ngn(70))},
		})
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	errs := make(chan error, 2)
	go func() { errs <- hold() }()
	go func() { errs <- hold() }()
	e1, e2 := <-errs, <-errs
	// exactly one should succeed, one should fail (overdraw).
	oks := 0
	if e1 == nil {
		oks++
	}
	if e2 == nil {
		oks++
	}
	if oks != 1 {
		t.Fatalf("expected exactly one hold to succeed, got %d (e1=%v e2=%v)", oks, e1, e2)
	}
	// available never went negative: it is 30.
	if got, _ := NewReader(h.Pool).Available(ctx, biz, money.NGN); got.Amount() != 30 {
		t.Fatalf("available after one hold = %d, want 30", got.Amount())
	}
}

// The owner AUTO-PAYOUT setting round-trips through the service (sprint 015 §8a): default off, enabling
// persists onto the available wallet's scheme, GET reflects it, and the clearing_window is preserved.
func TestIntegration_OwnerAutoPayout_SetGet(t *testing.T) {
	h := testinfra.New(t)
	biz := seedBiz(t, h)
	ctx := context.Background()
	svc := NewService(h.Pool, money.NGN, testLog())

	// default: off, even before the wallet exists.
	got := svc.OwnerAutoPayout(ctx, biz)
	if !got.IsOk() || got.Value().Enabled {
		t.Fatalf("default auto-payout should be OFF, got ok=%v enabled=%v", got.IsOk(), got.Value().Enabled)
	}

	// enabling with no account is a validation error.
	bad := svc.SetOwnerAutoPayout(ctx, biz, SetAutoPayoutReq{Enabled: true})
	if bad.IsOk() {
		t.Fatal("enabling auto-payout without an account should fail validation")
	}

	// give the available wallet a clearing_window first, to prove the set preserves it.
	acctID := uuid.NewString()
	err := func() error {
		tx, e := h.Pool.Begin(ctx)
		if e != nil {
			return e
		}
		defer tx.Rollback(ctx)
		w, e := NewEngine().Ensure(ctx, tx, Business(biz), KindAvailable, money.NGN)
		if e != nil {
			return e
		}
		cw := &ClearingWindow{Card: "24h", Transfer: "0", Cash: "0"}
		if e = dbSetScheme(ctx, tx, w.ID, MarshalScheme(cw, false, nil)); e != nil {
			return e
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		t.Fatalf("seed clearing window: %v", err)
	}

	// enable.
	set := svc.SetOwnerAutoPayout(ctx, biz, SetAutoPayoutReq{Enabled: true, AccountID: acctID, MinAmountMinor: 500000, Time: "06:00"})
	if !set.IsOk() || !set.Value().Enabled || set.Value().AccountID != acctID {
		t.Fatalf("set failed: ok=%v %+v", set.IsOk(), set.Value())
	}

	// GET reflects it.
	after := svc.OwnerAutoPayout(ctx, biz)
	if !after.IsOk() || !after.Value().Enabled || after.Value().MinAmountMinor != 500000 {
		t.Fatalf("get after set wrong: %+v", after.Value())
	}

	// the clearing_window survived the scheme rewrite.
	var scheme string
	h.Pool.QueryRow(ctx, `SELECT scheme FROM wallets WHERE owner_type='business' AND owner_id=$1 AND kind='available'`, biz).Scan(&scheme)
	if cw := SchemeClearingWindow(scheme); cw == nil || cw.Card != "24h" {
		t.Fatalf("clearing_window lost after auto-payout set: scheme=%s", scheme)
	}

	// the candidate reader lists every ENABLED wallet (the balance-vs-min gate lives downstream in the
	// payout service's RunAutoPayouts, not in the reader). So this enabled wallet IS a candidate, carrying
	// its policy — and the worker will skip it because its spendable (0) is below the 500000 min.
	cands, _ := NewReader(h.Pool).ListAutoPayouts(ctx, money.NGN)
	var found *AutoPayoutCandidate
	for i := range cands {
		if cands[i].BusinessID == biz {
			found = &cands[i]
		}
	}
	if found == nil {
		t.Fatal("an enabled wallet should appear in the auto-payout candidate list")
	}
	if found.Policy.MinAmountMinor != 500000 || found.Spendable.Amount() != 0 {
		t.Fatalf("candidate policy/balance wrong: min=%d spendable=%d", found.Policy.MinAmountMinor, found.Spendable.Amount())
	}

	// disabling persists too.
	off := svc.SetOwnerAutoPayout(ctx, biz, SetAutoPayoutReq{Enabled: false})
	if !off.IsOk() || off.Value().Enabled {
		t.Fatalf("disable failed: %+v", off.Value())
	}
}

// dbSetScheme is a tiny test helper to write a wallet scheme inside a tx.
func dbSetScheme(ctx context.Context, tx pgx.Tx, walletID uuid.UUID, scheme string) error {
	_, err := tx.Exec(ctx, `UPDATE wallets SET scheme=$1, updated_at=now() WHERE id=$2`, scheme, walletID)
	return err
}

// lockKeyWallet resolves the business available wallet id (so the concurrency test can lock it).
func lockKeyWallet(t *testing.T, h *testinfra.Harness, biz uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := h.Pool.QueryRow(context.Background(),
		`SELECT id FROM wallets WHERE owner_type='business' AND owner_id=$1 AND kind='available'`, biz).Scan(&id)
	if err == pgx.ErrNoRows {
		// not created yet — lock a deterministic placeholder (the lock is advisory, keyed by id text).
		return biz
	}
	if err != nil {
		t.Fatal(err)
	}
	return id
}

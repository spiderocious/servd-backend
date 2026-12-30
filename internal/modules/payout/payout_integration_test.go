//go:build integration

// Payout integration tests prove the withdrawal paths against a live Postgres + the mock provider:
// a payout executes only after manager approval, the available→payout ledger move happens in the
// SAME tx as the status flip (and keeps the ledger balanced), a provider failure REVERSES the hold,
// and verify-before-retry settles a still-processing payout. Behind the `integration` tag.
package payout

import (
	"context"
	"sync"
	"testing"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

// testLog is declared in payout_test.go (always compiled); reuse it here under the integration tag.

type staticProvider struct{ p providers.PaymentProvider }

func (s staticProvider) Payment(ctx context.Context) (providers.PaymentProvider, error) {
	return s.p, nil
}

func seedBusiness(t *testing.T, h *testinfra.Harness) uuid.UUID {
	t.Helper()
	var biz uuid.UUID
	if err := h.Pool.QueryRow(context.Background(),
		`INSERT INTO businesses (name, slug) VALUES ('Payout Diner','payout-diner') RETURNING id`).Scan(&biz); err != nil {
		t.Fatalf("seed business: %v", err)
	}
	return biz
}

// seedUser creates a real user to act as the payout approver (approved_by has a users FK).
func seedUser(t *testing.T, h *testinfra.Harness, biz uuid.UUID) uuid.UUID {
	t.Helper()
	var u uuid.UUID
	if err := h.Pool.QueryRow(context.Background(),
		`INSERT INTO users (business_id, name) VALUES ($1,'Owner') RETURNING id`, biz).Scan(&u); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return u
}

// seedAvailable credits the business's available ledger account by posting a balanced order-capture
// style journal (debit receivable, credit available). This is the money a payout draws down.
func seedAvailable(t *testing.T, h *testinfra.Harness, biz uuid.UUID, minor int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	amt := money.New(minor, money.NGN)
	if _, err := wallet.Post(ctx, tx, wallet.Spec{
		BusinessID: biz, Kind: wallet.JKindOrderCapture, IdempotencyKey: "seed:" + uuid.NewString(),
		Memo: "seed available",
		Lines: []wallet.Entry{
			wallet.Debit(wallet.Platform(), wallet.KindExternal, amt),
			wallet.Credit(wallet.Business(biz), wallet.KindAvailable, amt),
		},
	}); err != nil {
		t.Fatalf("seed available post: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed: %v", err)
	}
}

// seedAccount writes a verified payout account straight through the repo — the OTP-confirmed add flow
// has its own tests (TestAddAccountFlow); these tests only need an account to pay out to.
func seedAccount(t *testing.T, svc *service, biz uuid.UUID, makeDefault bool) AccountView {
	t.Helper()
	a, err := svc.repo.CreateAccount(context.Background(), db.CreatePayoutAccountParams{
		BusinessID: biz, BankCode: "058", AccountNumber: "0123456789", AccountName: "TEST ACCOUNT",
		Verified: true, IsDefault: makeDefault,
	})
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	return toAccountView(a)
}

func liveService(h *testinfra.Harness, out providers.Outcome) *service {
	mock := providers.NewMockPayment(testLog)
	mock.Script(out)
	return NewService(NewRepo(h.Pool), staticProvider{p: mock}, wallet.NewReader(h.Pool), StaticBanks{}, testLog)
}

// requestApproved walks a payout through add-account → request → approve, returning its id. The
// account setup (name-enquiry) always uses a success-scripted provider via setupSvc so the walk
// succeeds even when the caller's execution service is scripted to fail the transfer; approver is a
// real seeded user (approved_by has a users FK).
func requestApproved(t *testing.T, h *testinfra.Harness, setupSvc *service, biz uuid.UUID, amount int64) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	approver := seedUser(t, h, biz)
	acc := seedAccount(t, setupSvc, biz, true)
	req := setupSvc.Request(ctx, biz, RequestReq{AccountID: acc.ID, AmountMinor: amount})
	if !req.IsOk() {
		t.Fatalf("request: %s / %s", req.Failure().Code.Identity, req.Failure().Diagnostic)
	}
	id := uuid.MustParse(req.Value().ID)
	ap := setupSvc.ApprovePayout(ctx, biz, id, approver)
	if !ap.IsOk() {
		t.Fatalf("approve: %s", ap.Failure().Code.Identity)
	}
	return id
}

func TestIntegration_Payout_ExecutesAndHoldsLedgerBalanced(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeSuccess)
	biz := seedBusiness(t, h)
	seedAvailable(t, h, biz, 1_000_000)

	id := requestApproved(t, h, svc, biz, 400_000)

	n, err := svc.RunApproved(ctx, 50)
	if err != nil {
		t.Fatalf("run approved: %v", err)
	}
	if n != 1 {
		t.Fatalf("executed=%d want 1", n)
	}

	// payout completed (mock success completes synchronously)
	var status string
	h.Pool.QueryRow(ctx, `SELECT status FROM payouts WHERE id=$1`, id).Scan(&status)
	if status != StatusCompleted {
		t.Fatalf("status=%s want completed", status)
	}

	// ledger balanced; available reduced by the payout; a payout journal exists
	r := wallet.NewReader(h.Pool)
	if im, _ := r.ImbalanceCount(ctx); im != 0 {
		t.Fatalf("ledger imbalance=%d want 0", im)
	}
	avail, _ := r.Available(ctx, biz, money.NGN)
	if avail.Amount() != 600_000 {
		t.Fatalf("available=%d want 600000 (1,000,000 - 400,000)", avail.Amount())
	}
	// A completed payout posts TWO payout-kind journals (sprint 015 §7c): the hold
	// (available → payout_clearing) and the sent leg (payout_clearing → external) once the money has
	// left the system. Both are idempotent on their own keys.
	var payoutJournals int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM journals WHERE kind='payout' AND business_id=$1`, biz).Scan(&payoutJournals)
	if payoutJournals != 2 {
		t.Fatalf("payout journals=%d want 2 (hold + sent)", payoutJournals)
	}
	// payout_clearing nets to zero after the sent leg drains it.
	r2 := wallet.NewReader(h.Pool)
	if pc, _ := r2.OwnerBalance(ctx, wallet.Platform(), wallet.KindPayoutClearing, money.NGN); pc.Amount() != 0 {
		t.Fatalf("payout_clearing=%d want 0 after sent leg", pc.Amount())
	}

	// a second pass is idempotent (nothing left approved)
	if n2, _ := svc.RunApproved(ctx, 50); n2 != 0 {
		t.Fatalf("second pass executed=%d want 0", n2)
	}
}

func TestIntegration_Payout_ProviderFailureReversesHold(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	setup := liveService(h, providers.OutcomeSuccess) // name-enquiry + approve walk succeeds
	svc := liveService(h, providers.OutcomeFailure)   // the transfer fails
	biz := seedBusiness(t, h)
	seedAvailable(t, h, biz, 1_000_000)

	id := requestApproved(t, h, setup, biz, 400_000)

	if _, err := svc.RunApproved(ctx, 50); err != nil {
		t.Fatalf("run approved: %v", err)
	}

	var status string
	h.Pool.QueryRow(ctx, `SELECT status FROM payouts WHERE id=$1`, id).Scan(&status)
	if status != StatusFailed {
		t.Fatalf("status=%s want failed", status)
	}
	// the hold was reversed: available is back to the full seeded amount, ledger balanced.
	r := wallet.NewReader(h.Pool)
	if im, _ := r.ImbalanceCount(ctx); im != 0 {
		t.Fatalf("ledger imbalance=%d want 0", im)
	}
	avail, _ := r.Available(ctx, biz, money.NGN)
	if avail.Amount() != 1_000_000 {
		t.Fatalf("available=%d want 1000000 (hold reversed)", avail.Amount())
	}
	// both the payout hold and its reversal journals exist (net zero on available)
	var payoutJ, revJ int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM journals WHERE kind='payout' AND business_id=$1`, biz).Scan(&payoutJ)
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM journals WHERE kind='reversal' AND business_id=$1`, biz).Scan(&revJ)
	if payoutJ != 1 || revJ != 1 {
		t.Fatalf("journals payout=%d reversal=%d want 1/1", payoutJ, revJ)
	}
}

func TestIntegration_Payout_VerifyProcessingSettles(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	// Pending outcome → the transfer returns "processing"; execution holds funds but leaves the
	// payout processing, to be settled by the verify pass.
	svc := liveService(h, providers.OutcomePending)
	biz := seedBusiness(t, h)
	seedAvailable(t, h, biz, 1_000_000)

	id := requestApproved(t, h, svc, biz, 300_000)
	if _, err := svc.RunApproved(ctx, 50); err != nil {
		t.Fatalf("run approved: %v", err)
	}
	var status string
	h.Pool.QueryRow(ctx, `SELECT status FROM payouts WHERE id=$1`, id).Scan(&status)
	if status != StatusProcessing {
		t.Fatalf("status=%s want processing after a pending transfer", status)
	}

	// now switch the mock to success so VerifyTransfer reports completed, and run the verify pass.
	svc2 := liveService(h, providers.OutcomeSuccess)
	// reuse the same repo/pool; the provider is what changed.
	n, err := svc2.VerifyProcessing(ctx, 50)
	if err != nil {
		t.Fatalf("verify processing: %v", err)
	}
	if n != 1 {
		t.Fatalf("settled=%d want 1", n)
	}
	h.Pool.QueryRow(ctx, `SELECT status FROM payouts WHERE id=$1`, id).Scan(&status)
	if status != StatusCompleted {
		t.Fatalf("status=%s want completed after verify", status)
	}
	if im, _ := wallet.NewReader(h.Pool).ImbalanceCount(ctx); im != 0 {
		t.Fatalf("ledger imbalance=%d want 0", im)
	}
}

// TC-CONC-12 / TC-MON-30 — PAYOUT EXECUTION OVERDRAW. This is the test that decides whether BUG-06
// is a P2 request-stage gap or a hidden P0 money-loss. Two payouts each pass the request-time check
// (each ≤ available) but TOGETHER exceed available. Both are approved, then the worker executes BOTH
// via RunApproved. If the hold step (executeOne) posts the available-debit WITHOUT re-checking
// solvency, `available` goes NEGATIVE — Servd transfers out more than the restaurant earned.
func TestIntegration_Payout_ConcurrentApproved_Overdraw(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeSuccess)
	biz := seedBusiness(t, h)
	seedAvailable(t, h, biz, 1_000_000) // ₦10,000.00 available

	// two payouts, each 600_000 — each ≤ available at request time, but 1_200_000 together > 1_000_000.
	id1 := requestApproved(t, h, svc, biz, 600_000)
	id2 := requestApproved(t, h, svc, biz, 600_000)

	// the worker executes ALL approved payouts in one pass.
	n, err := svc.RunApproved(ctx, 50)
	if err != nil {
		t.Fatalf("run approved: %v", err)
	}

	r := wallet.NewReader(h.Pool)
	avail, _ := r.Available(ctx, biz, money.NGN)
	im, _ := r.ImbalanceCount(ctx)

	var s1, s2 string
	h.Pool.QueryRow(ctx, `SELECT status FROM payouts WHERE id=$1`, id1).Scan(&s1)
	h.Pool.QueryRow(ctx, `SELECT status FROM payouts WHERE id=$1`, id2).Scan(&s2)
	t.Logf("[BUG-06 execution] executed=%d, payout statuses=%s/%s, available=%d (seeded 1,000,000; two 600,000 payouts), imbalance=%d",
		n, s1, s2, avail.Amount(), im)

	// The ledger must always stay internally balanced (this is NOT what protects solvency).
	if im != 0 {
		t.Fatalf("ledger imbalance=%d want 0", im)
	}
	// THE INVARIANT UNDER TEST: available must never go negative. If both 600k payouts executed,
	// available would be -200_000 — money created/overdrawn. A correct system holds solvency here
	// (second execute should fail/skip, leaving available >= 0).
	if avail.Amount() < 0 {
		t.Fatalf("OVERDRAW (BUG-06 is P0): available=%d went NEGATIVE after two 600k payouts on 1,000,000 "+
			"(executed=%d, statuses=%s/%s) — executeOne holds funds with no solvency re-check", avail.Amount(), n, s1, s2)
	}
	t.Logf("available stayed non-negative (%d) — BUG-06 bounded to request-stage (P2)", avail.Amount())
}

// A true two-worker race: two services call RunApproved concurrently on the same two approved
// payouts. Proves whether MarkProcessing's status guard + the hold serialise correctly, or whether
// the lack of a solvency check lets both drain available below zero under real concurrency.
func TestIntegration_Payout_ConcurrentWorkers_Overdraw(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	setup := liveService(h, providers.OutcomeSuccess)
	biz := seedBusiness(t, h)
	seedAvailable(t, h, biz, 1_000_000)

	requestApproved(t, h, setup, biz, 600_000)
	requestApproved(t, h, setup, biz, 600_000)

	// two independent worker services execute in parallel (mimics two worker replicas / a retry
	// overlapping the tick). Each has its own scripted mock; both share the same pool/repo.
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := liveService(h, providers.OutcomeSuccess)
			_, _ = s.RunApproved(ctx, 50)
		}()
	}
	wg.Wait()

	r := wallet.NewReader(h.Pool)
	avail, _ := r.Available(ctx, biz, money.NGN)
	im, _ := r.ImbalanceCount(ctx)
	var completed int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM payouts WHERE business_id=$1 AND status IN ('processing','completed')`, biz).Scan(&completed)
	t.Logf("[BUG-06 two-worker race] completed/processing=%d, available=%d, imbalance=%d", completed, avail.Amount(), im)
	if im != 0 {
		t.Fatalf("ledger imbalance=%d want 0 (two-worker race corrupted the ledger)", im)
	}
	if avail.Amount() < 0 {
		t.Fatalf("OVERDRAW under two-worker race: available=%d negative (completed/processing=%d)", avail.Amount(), completed)
	}
}

func TestIntegration_Payout_InsufficientFundsRejected(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeSuccess)
	biz := seedBusiness(t, h)
	seedAvailable(t, h, biz, 100_000)

	acc := seedAccount(t, svc, biz, false)
	res := svc.Request(ctx, biz, RequestReq{AccountID: acc.ID, AmountMinor: 500_000})
	if res.IsOk() || res.Failure().Code.Identity != CodeInsufficientFunds.Identity {
		t.Fatalf("expected insufficient funds, got %+v", res)
	}
}

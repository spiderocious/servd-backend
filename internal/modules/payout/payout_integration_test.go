//go:build integration

// Payout integration tests prove the withdrawal paths against a live Postgres + the mock provider:
// a payout executes only after manager approval, the available→payout ledger move happens in the
// SAME tx as the status flip (and keeps the ledger balanced), a provider failure REVERSES the hold,
// and verify-before-retry settles a still-processing payout. Behind the `integration` tag.
package payout

import (
	"context"
	"testing"

	"servd/backend/internal/platform/ledger"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

// testLog is declared in payout_test.go (always compiled); reuse it here under the integration tag.

type staticProvider struct{ p providers.PaymentProvider }

func (s staticProvider) Payment(ctx context.Context) (providers.PaymentProvider, error) { return s.p, nil }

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
	if _, err := ledger.Post(ctx, tx, ledger.Spec{
		BusinessID: biz, Kind: ledger.KindOrderCapture, IdempotencyKey: "seed:" + uuid.NewString(),
		Memo: "seed available",
		Lines: []ledger.Entry{
			ledger.Debit(ledger.AccountReceivable, amt),
			ledger.Credit(ledger.AccountAvailable, amt),
		},
	}); err != nil {
		t.Fatalf("seed available post: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed: %v", err)
	}
}

func liveService(h *testinfra.Harness, out providers.Outcome) *service {
	mock := providers.NewMockPayment(testLog)
	mock.Script(out)
	return NewService(NewRepo(h.Pool), staticProvider{p: mock}, ledger.NewReader(h.Pool), StaticBanks{}, testLog)
}

// requestApproved walks a payout through add-account → request → approve, returning its id. The
// account setup (name-enquiry) always uses a success-scripted provider via setupSvc so the walk
// succeeds even when the caller's execution service is scripted to fail the transfer; approver is a
// real seeded user (approved_by has a users FK).
func requestApproved(t *testing.T, h *testinfra.Harness, setupSvc *service, biz uuid.UUID, amount int64) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	approver := seedUser(t, h, biz)
	acc := setupSvc.AddAccount(ctx, biz, AddAccountReq{BankCode: "058", AccountNumber: "0123456789", MakeDefault: true})
	if !acc.IsOk() {
		t.Fatalf("add account: %s", acc.Failure().Code.Identity)
	}
	req := setupSvc.Request(ctx, biz, RequestReq{AccountID: acc.Value().ID, AmountMinor: amount})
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
	r := ledger.NewReader(h.Pool)
	if im, _ := r.ImbalanceCount(ctx); im != 0 {
		t.Fatalf("ledger imbalance=%d want 0", im)
	}
	avail, _ := r.Available(ctx, biz, money.NGN)
	if avail.Amount() != 600_000 {
		t.Fatalf("available=%d want 600000 (1,000,000 - 400,000)", avail.Amount())
	}
	var payoutJournals int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM ledger_journals WHERE kind='payout' AND business_id=$1`, biz).Scan(&payoutJournals)
	if payoutJournals != 1 {
		t.Fatalf("payout journals=%d want 1", payoutJournals)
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
	r := ledger.NewReader(h.Pool)
	if im, _ := r.ImbalanceCount(ctx); im != 0 {
		t.Fatalf("ledger imbalance=%d want 0", im)
	}
	avail, _ := r.Available(ctx, biz, money.NGN)
	if avail.Amount() != 1_000_000 {
		t.Fatalf("available=%d want 1000000 (hold reversed)", avail.Amount())
	}
	// both the payout hold and its reversal journals exist (net zero on available)
	var payoutJ, revJ int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM ledger_journals WHERE kind='payout' AND business_id=$1`, biz).Scan(&payoutJ)
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM ledger_journals WHERE kind='reversal' AND business_id=$1`, biz).Scan(&revJ)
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
	if im, _ := ledger.NewReader(h.Pool).ImbalanceCount(ctx); im != 0 {
		t.Fatalf("ledger imbalance=%d want 0", im)
	}
}

func TestIntegration_Payout_InsufficientFundsRejected(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeSuccess)
	biz := seedBusiness(t, h)
	seedAvailable(t, h, biz, 100_000)

	acc := svc.AddAccount(ctx, biz, AddAccountReq{BankCode: "058", AccountNumber: "0123456789"})
	if !acc.IsOk() {
		t.Fatalf("add account: %s", acc.Failure().Code.Identity)
	}
	res := svc.Request(ctx, biz, RequestReq{AccountID: acc.Value().ID, AmountMinor: 500_000})
	if res.IsOk() || res.Failure().Code.Identity != CodeInsufficientFunds.Identity {
		t.Fatalf("expected insufficient funds, got %+v", res)
	}
}

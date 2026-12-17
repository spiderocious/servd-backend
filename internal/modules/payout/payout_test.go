package payout

import (
	"context"
	"io"
	"log/slog"
	"testing"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

var testLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// ============================ in-memory fake repo ============================

// fakeRepo covers the request/approve/reject/account seam tests. The executor (RunApproved) posts to
// the ledger on a real pgx.Tx, so it is covered by the integration test, not here.
type fakeRepo struct {
	accounts map[uuid.UUID]db.PayoutAccount
	payouts  map[uuid.UUID]db.Payout
	events   []string
	// availInTx is what AvailableInTx returns inside the execute hold tx (BUG-06 solvency check).
	// Default huge so the existing single-payout tests always pass the check; a test can lower it.
	availInTx int64
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{accounts: map[uuid.UUID]db.PayoutAccount{}, payouts: map[uuid.UUID]db.Payout{}, availInTx: 1 << 62}
}

func (f *fakeRepo) Tx(ctx context.Context, fn func(TxRepository) error) error { return fn(&fakeTx{f: f}) }

func (f *fakeRepo) CreateAccount(ctx context.Context, p db.CreatePayoutAccountParams) (db.PayoutAccount, error) {
	a := db.PayoutAccount{ID: uuid.New(), BusinessID: p.BusinessID, BankCode: p.BankCode,
		AccountNumber: p.AccountNumber, AccountName: p.AccountName, Verified: p.Verified, IsDefault: p.IsDefault}
	f.accounts[a.ID] = a
	return a, nil
}
func (f *fakeRepo) GetAccount(ctx context.Context, businessID, id uuid.UUID) (db.PayoutAccount, bool, error) {
	a, ok := f.accounts[id]
	if !ok || a.BusinessID != businessID {
		return db.PayoutAccount{}, false, nil
	}
	return a, true, nil
}
func (f *fakeRepo) ListAccounts(ctx context.Context, businessID uuid.UUID) ([]db.PayoutAccount, error) {
	var out []db.PayoutAccount
	for _, a := range f.accounts {
		if a.BusinessID == businessID {
			out = append(out, a)
		}
	}
	return out, nil
}
func (f *fakeRepo) ClearDefaults(ctx context.Context, businessID uuid.UUID) error {
	for id, a := range f.accounts {
		if a.BusinessID == businessID {
			a.IsDefault = false
			f.accounts[id] = a
		}
	}
	return nil
}
func (f *fakeRepo) SetDefault(ctx context.Context, businessID, id uuid.UUID) (db.PayoutAccount, error) {
	a := f.accounts[id]
	a.IsDefault = true
	f.accounts[id] = a
	return a, nil
}
func (f *fakeRepo) CreatePayout(ctx context.Context, p db.CreatePayoutParams) (db.Payout, error) {
	po := db.Payout{ID: uuid.New(), BusinessID: p.BusinessID, PayoutAccountID: p.PayoutAccountID,
		AmountMinor: p.AmountMinor, Currency: p.Currency, Status: p.Status, IdempotencyKey: p.IdempotencyKey,
		RequestedBy: p.RequestedBy}
	f.payouts[po.ID] = po
	return po, nil
}
func (f *fakeRepo) GetPayout(ctx context.Context, businessID, id uuid.UUID) (db.Payout, bool, error) {
	p, ok := f.payouts[id]
	if !ok || p.BusinessID != businessID {
		return db.Payout{}, false, nil
	}
	return p, true, nil
}
func (f *fakeRepo) Approve(ctx context.Context, businessID, id, approvedBy uuid.UUID) (db.Payout, bool, error) {
	p, ok := f.payouts[id]
	if !ok || p.BusinessID != businessID || p.Status != StatusRequested {
		return db.Payout{}, false, nil
	}
	p.Status = StatusApproved
	p.ApprovedBy = pgtype.UUID{Bytes: approvedBy, Valid: true}
	f.payouts[id] = p
	return p, true, nil
}
func (f *fakeRepo) Reject(ctx context.Context, businessID, id, approvedBy uuid.UUID, reason string) (db.Payout, bool, error) {
	p, ok := f.payouts[id]
	if !ok || p.BusinessID != businessID || p.Status != StatusRequested {
		return db.Payout{}, false, nil
	}
	p.Status = StatusRejected
	if reason != "" {
		p.FailureReason = &reason
	}
	f.payouts[id] = p
	return p, true, nil
}
func (f *fakeRepo) Requeue(ctx context.Context, businessID, id uuid.UUID) (db.Payout, bool, error) {
	p, ok := f.payouts[id]
	if !ok || p.BusinessID != businessID || p.Status != StatusFailed {
		return db.Payout{}, false, nil
	}
	p.Status = StatusApproved
	p.FailureReason = nil
	p.ProviderRef = nil
	f.payouts[id] = p
	return p, true, nil
}
func (f *fakeRepo) ListPayouts(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.Payout, error) {
	var out []db.Payout
	for _, p := range f.payouts {
		if p.BusinessID == businessID {
			out = append(out, p)
		}
	}
	return out, nil
}
func (f *fakeRepo) ListApproved(ctx context.Context, limit int32) ([]db.Payout, error)   { return nil, nil }
func (f *fakeRepo) ListProcessing(ctx context.Context, limit int32) ([]db.Payout, error) { return nil, nil }
func (f *fakeRepo) SetProviderRef(ctx context.Context, id uuid.UUID, providerRef string) error {
	return nil
}
func (f *fakeRepo) MarkCompleted(ctx context.Context, id uuid.UUID, providerRef, receipt *string) (db.Payout, error) {
	return f.payouts[id], nil
}
func (f *fakeRepo) MarkFailed(ctx context.Context, id uuid.UUID, reason string) (db.Payout, error) {
	return f.payouts[id], nil
}

type fakeTx struct{ f *fakeRepo }

func (t *fakeTx) Tx() pgx.Tx { return nil }
func (t *fakeTx) LockBusinessLedger(ctx context.Context, _ uuid.UUID) error { return nil }
func (t *fakeTx) AvailableInTx(ctx context.Context, _ uuid.UUID, cur money.Currency) (money.Money, error) {
	return money.New(t.f.availInTx, cur), nil
}
func (t *fakeTx) FailApprovedInTx(ctx context.Context, id uuid.UUID, reason string) (bool, error) {
	p, ok := t.f.payouts[id]
	if !ok || p.Status != StatusApproved {
		return false, nil
	}
	p.Status = StatusFailed
	p.FailureReason = &reason
	t.f.payouts[id] = p
	return true, nil
}
func (t *fakeTx) MarkProcessing(ctx context.Context, id uuid.UUID, providerRef *string) (db.Payout, bool, error) {
	return db.Payout{}, false, nil
}
func (t *fakeTx) Enqueue(ctx context.Context, kind string, _, _ *uuid.UUID, _ any) error {
	t.f.events = append(t.f.events, kind)
	return nil
}

// ============================ fakes: provider + balances ============================

type scriptedProvider struct{ m *providers.MockPayment }

func newScriptedProvider(o providers.Outcome) scriptedProvider {
	m := providers.NewMockPayment(testLog)
	m.Script(o)
	return scriptedProvider{m: m}
}
func (p scriptedProvider) Payment(ctx context.Context) (providers.PaymentProvider, error) {
	return p.m, nil
}

type fakeBalances struct{ available int64 }

func (b fakeBalances) Available(ctx context.Context, businessID uuid.UUID, cur money.Currency) (money.Money, error) {
	return money.New(b.available, cur), nil
}

// ============================ helpers ============================

func newSvc(f *fakeRepo, out providers.Outcome, available int64) *service {
	return NewService(f, newScriptedProvider(out), fakeBalances{available: available}, StaticBanks{}, testLog)
}

func assertOk[T any](t *testing.T, r httpx.ServiceResult[T], want codes.Code) {
	t.Helper()
	if !r.IsOk() {
		t.Fatalf("expected ok %s, got failure %s", want.Identity, r.Failure().Code.Identity)
	}
	if got := r.SuccessCode().Identity; got != want.Identity {
		t.Fatalf("code = %s, want %s", got, want.Identity)
	}
}

func assertFail[T any](t *testing.T, r httpx.ServiceResult[T], want codes.Code) {
	t.Helper()
	if r.IsOk() {
		t.Fatalf("expected failure %s, got ok", want.Identity)
	}
	if got := r.Failure().Code.Identity; got != want.Identity {
		t.Fatalf("code = %s, want %s", got, want.Identity)
	}
}

func (f *fakeRepo) seedAccount(businessID uuid.UUID, verified bool) db.PayoutAccount {
	a := db.PayoutAccount{ID: uuid.New(), BusinessID: businessID, BankCode: "058",
		AccountNumber: "0123456789", AccountName: "TEST", Verified: verified}
	f.accounts[a.ID] = a
	return a
}

// ============================ tests ============================

func TestAddAccount(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()

	t.Run("name-enquiry success stores verified account with masked number", func(t *testing.T) {
		f := newFakeRepo()
		res := newSvc(f, providers.OutcomeSuccess, 0).AddAccount(ctx, biz, AddAccountReq{BankCode: "058", AccountNumber: "0123456789"})
		assertOk(t, res, CodeAccountAdded)
		if !res.Value().Verified {
			t.Fatal("account should be verified by the name-enquiry")
		}
		if res.Value().AccountNumber == "0123456789" {
			t.Fatal("account number must be masked in the view")
		}
	})

	t.Run("name-enquiry failure rejected", func(t *testing.T) {
		f := newFakeRepo()
		res := newSvc(f, providers.OutcomeFailure, 0).AddAccount(ctx, biz, AddAccountReq{BankCode: "058", AccountNumber: "0123456789"})
		assertFail(t, res, CodeNameMismatch)
	})

	t.Run("missing fields", func(t *testing.T) {
		f := newFakeRepo()
		assertFail(t, newSvc(f, providers.OutcomeSuccess, 0).AddAccount(ctx, biz, AddAccountReq{}), CodeValidation)
	})
}

func TestRequest(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()

	t.Run("happy path within balance", func(t *testing.T) {
		f := newFakeRepo()
		a := f.seedAccount(biz, true)
		res := newSvc(f, providers.OutcomeSuccess, 1_000_000).Request(ctx, biz, RequestReq{AccountID: a.ID.String(), AmountMinor: 500_000})
		assertOk(t, res, CodePayoutRequested)
		if res.Value().Status != StatusRequested {
			t.Fatalf("status = %s, want requested", res.Value().Status)
		}
	})

	t.Run("insufficient funds", func(t *testing.T) {
		f := newFakeRepo()
		a := f.seedAccount(biz, true)
		assertFail(t, newSvc(f, providers.OutcomeSuccess, 100_000).Request(ctx, biz, RequestReq{AccountID: a.ID.String(), AmountMinor: 500_000}), CodeInsufficientFunds)
	})

	t.Run("unverified account", func(t *testing.T) {
		f := newFakeRepo()
		a := f.seedAccount(biz, false)
		assertFail(t, newSvc(f, providers.OutcomeSuccess, 1_000_000).Request(ctx, biz, RequestReq{AccountID: a.ID.String(), AmountMinor: 100_000}), CodeUnverifiedAccount)
	})

	t.Run("bad amount", func(t *testing.T) {
		f := newFakeRepo()
		a := f.seedAccount(biz, true)
		assertFail(t, newSvc(f, providers.OutcomeSuccess, 1_000_000).Request(ctx, biz, RequestReq{AccountID: a.ID.String(), AmountMinor: 0}), CodeBadAmount)
	})

	t.Run("unknown account", func(t *testing.T) {
		f := newFakeRepo()
		assertFail(t, newSvc(f, providers.OutcomeSuccess, 1_000_000).Request(ctx, biz, RequestReq{AccountID: uuid.NewString(), AmountMinor: 100_000}), CodeAccountNotFound)
	})
}

func TestApproveReject(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()
	approver := uuid.New()

	t.Run("approve a requested payout", func(t *testing.T) {
		f := newFakeRepo()
		a := f.seedAccount(biz, true)
		svc := newSvc(f, providers.OutcomeSuccess, 1_000_000)
		req := svc.Request(ctx, biz, RequestReq{AccountID: a.ID.String(), AmountMinor: 100_000})
		id := uuid.MustParse(req.Value().ID)
		res := svc.ApprovePayout(ctx, biz, id, approver)
		assertOk(t, res, CodePayoutApproved)
		if res.Value().Status != StatusApproved {
			t.Fatalf("status = %s, want approved", res.Value().Status)
		}
	})

	t.Run("approve twice → not approvable", func(t *testing.T) {
		f := newFakeRepo()
		a := f.seedAccount(biz, true)
		svc := newSvc(f, providers.OutcomeSuccess, 1_000_000)
		req := svc.Request(ctx, biz, RequestReq{AccountID: a.ID.String(), AmountMinor: 100_000})
		id := uuid.MustParse(req.Value().ID)
		svc.ApprovePayout(ctx, biz, id, approver)
		assertFail(t, svc.ApprovePayout(ctx, biz, id, approver), CodeNotApprovable)
	})

	t.Run("reject a requested payout", func(t *testing.T) {
		f := newFakeRepo()
		a := f.seedAccount(biz, true)
		svc := newSvc(f, providers.OutcomeSuccess, 1_000_000)
		req := svc.Request(ctx, biz, RequestReq{AccountID: a.ID.String(), AmountMinor: 100_000})
		id := uuid.MustParse(req.Value().ID)
		res := svc.RejectPayout(ctx, biz, id, approver, RejectReq{Reason: "looks off"})
		assertOk(t, res, CodePayoutRejected)
	})

	t.Run("approve unknown → not found", func(t *testing.T) {
		f := newFakeRepo()
		assertFail(t, newSvc(f, providers.OutcomeSuccess, 0).ApprovePayout(ctx, biz, uuid.New(), approver), CodePayoutNotFound)
	})
}

func TestResolveAndBanks(t *testing.T) {
	ctx := context.Background()
	f := newFakeRepo()
	svc := newSvc(f, providers.OutcomeSuccess, 0)

	res := svc.Resolve(ctx, ResolveReq{BankCode: "058", AccountNumber: "0123456789"})
	assertOk(t, res, CodeNameResolved)
	if !res.Value().Resolved {
		t.Fatal("expected resolved name")
	}

	banks := svc.Banks(ctx)
	assertOk(t, banks, CodeBankList)
	if len(banks.Value()) == 0 {
		t.Fatal("expected a non-empty bank list")
	}
}

func TestBalance(t *testing.T) {
	f := newFakeRepo()
	res := newSvc(f, providers.OutcomeSuccess, 750_000).Balance(context.Background(), uuid.New())
	assertOk(t, res, CodeBalance)
	if res.Value().Available.Amount() != 750_000 {
		t.Fatalf("available = %d, want 750000", res.Value().Available.Amount())
	}
}

func TestCodesDistinct(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range []codes.Code{
		CodeAccountAdded, CodeAccountList, CodeAccountDefault, CodeNameResolved, CodePayoutRequested,
		CodePayoutApproved, CodePayoutRejected, CodePayoutList, CodePayoutDetail, CodeBankList, CodeBalance,
		CodeValidation, CodeBadAmount, CodeAccountNotFound, CodePayoutNotFound, CodeUnverifiedAccount,
		CodeInsufficientFunds, CodeNotApprovable, CodeNameMismatch, CodeProviderDown, CodePersist,
	} {
		if seen[c.Identity] {
			t.Fatalf("duplicate code identity %s", c.Identity)
		}
		seen[c.Identity] = true
	}
}

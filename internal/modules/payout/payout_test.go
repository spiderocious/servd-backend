package payout

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/otpdelivery"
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
	pins     map[uuid.UUID]db.PayoutPin
	events   []string
	// availInTx is what AvailableInTx returns inside the execute hold tx (BUG-06 solvency check).
	// Default huge so the existing single-payout tests always pass the check; a test can lower it.
	availInTx int64
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{accounts: map[uuid.UUID]db.PayoutAccount{}, payouts: map[uuid.UUID]db.Payout{}, availInTx: 1 << 62}
}

func (f *fakeRepo) Tx(ctx context.Context, fn func(TxRepository) error) error {
	return fn(&fakeTx{f: f})
}

func (f *fakeRepo) GetPin(ctx context.Context, businessID uuid.UUID) (db.PayoutPin, bool, error) {
	p, ok := f.pins[businessID]
	return p, ok, nil
}

func (f *fakeRepo) UpsertPin(ctx context.Context, businessID uuid.UUID, hash string) (db.PayoutPin, error) {
	if f.pins == nil {
		f.pins = map[uuid.UUID]db.PayoutPin{}
	}
	p := db.PayoutPin{BusinessID: businessID, PinHash: hash, ChangedAt: time.Now()}
	f.pins[businessID] = p
	return p, nil
}

func (f *fakeRepo) CreateAccount(ctx context.Context, p db.CreatePayoutAccountParams) (db.PayoutAccount, error) {
	a := db.PayoutAccount{ID: uuid.New(), BusinessID: p.BusinessID, BankCode: p.BankCode,
		AccountNumber: p.AccountNumber, AccountName: p.AccountName, Verified: p.Verified, IsDefault: p.IsDefault}
	f.accounts[a.ID] = a
	return a, nil
}
func (f *fakeRepo) OwnerEmail(ctx context.Context, businessID, userID uuid.UUID) (string, bool, error) {
	return "owner@example.com", true, nil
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
func (f *fakeRepo) ListApproved(ctx context.Context, limit int32) ([]db.Payout, error) {
	return nil, nil
}
func (f *fakeRepo) ListProcessing(ctx context.Context, limit int32) ([]db.Payout, error) {
	return nil, nil
}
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

func (t *fakeTx) Tx() pgx.Tx                                                { return nil }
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

// ---- add-account flow fakes ----

type fakeOTP struct {
	code  string
	tries int
	live  map[string]bool
}

func newFakeOTP() *fakeOTP { return &fakeOTP{code: "123456", live: map[string]bool{}} }
func (o *fakeOTP) Issue(ctx context.Context, id string) (string, error) {
	o.live[id] = true
	return o.code, nil
}
func (o *fakeOTP) Verify(ctx context.Context, id, code string) error {
	if !o.live[id] {
		return auth.ErrNoChallenge
	}
	o.tries++
	if o.tries > 5 {
		delete(o.live, id)
		return auth.ErrTooManyTries
	}
	if code != o.code {
		return auth.ErrWrongCode
	}
	delete(o.live, id)
	return nil
}

type fakeQueue struct {
	sent []otpdelivery.Purpose
	to   []string
}

func (q *fakeQueue) Enqueue(ctx context.Context, id, to string, p otpdelivery.Purpose) error {
	q.sent = append(q.sent, p)
	q.to = append(q.to, to)
	return nil
}

type fakePending struct{ m map[string]PendingAccount }

func (p *fakePending) Put(ctx context.Context, id string, a PendingAccount) error {
	p.m[id] = a
	return nil
}
func (p *fakePending) Get(ctx context.Context, id string) (PendingAccount, bool, error) {
	a, ok := p.m[id]
	return a, ok, nil
}
func (p *fakePending) Delete(ctx context.Context, id string) error { delete(p.m, id); return nil }

func newFlowSvc(f *fakeRepo, out providers.Outcome) (*service, *fakeQueue, *fakePending) {
	q, pend := &fakeQueue{}, &fakePending{m: map[string]PendingAccount{}}
	svc := newSvc(f, out, 0).WithAddFlow(AddFlow{OTP: newFakeOTP(), Queue: q, Pending: pend})
	return svc, q, pend
}

func TestAddAccountFlow(t *testing.T) {
	ctx := context.Background()
	biz, user := uuid.New(), uuid.New()
	req := AddAccountReq{BankCode: "058", AccountNumber: "0123456789"}

	t.Run("step 1 re-validates, emails a code and saves NOTHING", func(t *testing.T) {
		f := newFakeRepo()
		svc, q, pend := newFlowSvc(f, providers.OutcomeSuccess)
		res := svc.StartAddAccount(ctx, biz, user, req)
		assertOk(t, res, CodeAccountOTPSent)
		if len(f.accounts) != 0 {
			t.Fatal("no account may be saved before the code is confirmed")
		}
		if len(q.sent) != 1 || q.sent[0] != otpdelivery.PurposePayoutAccount || q.to[0] != "owner@example.com" {
			t.Fatalf("expected one payout-account email to the owner, got %v to %v", q.sent, q.to)
		}
		if len(pend.m) != 1 || res.Value().ChallengeID == "" || res.Value().Email != "o***@example.com" {
			t.Fatalf("pending/challenge not set up correctly: %+v", res.Value())
		}
	})

	t.Run("name-enquiry failure rejected, nothing parked or sent", func(t *testing.T) {
		f := newFakeRepo()
		svc, q, pend := newFlowSvc(f, providers.OutcomeFailure)
		assertFail(t, svc.StartAddAccount(ctx, biz, user, req), CodeNameMismatch)
		if len(q.sent) != 0 || len(pend.m) != 0 {
			t.Fatal("a failed re-validation must not email a code or park anything")
		}
	})

	t.Run("validation: empty, non-10-digit, unknown bank", func(t *testing.T) {
		svc, _, _ := newFlowSvc(newFakeRepo(), providers.OutcomeSuccess)
		assertFail(t, svc.StartAddAccount(ctx, biz, user, AddAccountReq{}), CodeValidation)
		assertFail(t, svc.StartAddAccount(ctx, biz, user, AddAccountReq{BankCode: "058", AccountNumber: "123"}), CodeValidation)
		assertFail(t, svc.StartAddAccount(ctx, biz, user, AddAccountReq{BankCode: "000-nope", AccountNumber: "0123456789"}), CodeValidation)
	})

	t.Run("duplicate rejected at step 1", func(t *testing.T) {
		f := newFakeRepo()
		f.accounts[uuid.New()] = db.PayoutAccount{BusinessID: biz, BankCode: "058", AccountNumber: "0123456789"}
		svc, q, _ := newFlowSvc(f, providers.OutcomeSuccess)
		assertFail(t, svc.StartAddAccount(ctx, biz, user, req), CodeAccountDuplicate)
		if len(q.sent) != 0 {
			t.Fatal("a duplicate must not trigger an email")
		}
	})

	t.Run("wrong code saves nothing; right code saves a verified, masked account", func(t *testing.T) {
		f := newFakeRepo()
		svc, _, _ := newFlowSvc(f, providers.OutcomeSuccess)
		ch := svc.StartAddAccount(ctx, biz, user, AddAccountReq{BankCode: "058", AccountNumber: "0123456789", MakeDefault: true}).Value()

		assertFail(t, svc.ConfirmAddAccount(ctx, biz, user, ConfirmAccountReq{ChallengeID: ch.ChallengeID, Code: "000000"}), CodeAccountOTPWrong)
		if len(f.accounts) != 0 {
			t.Fatal("a wrong code must not save the account")
		}
		res := svc.ConfirmAddAccount(ctx, biz, user, ConfirmAccountReq{ChallengeID: ch.ChallengeID, Code: "123456"})
		assertOk(t, res, CodeAccountAdded)
		if !res.Value().Verified || !res.Value().IsDefault || res.Value().AccountNumber == "0123456789" {
			t.Fatalf("expected verified default account with masked number, got %+v", res.Value())
		}
		// the challenge is single-use
		assertFail(t, svc.ConfirmAddAccount(ctx, biz, user, ConfirmAccountReq{ChallengeID: ch.ChallengeID, Code: "123456"}), CodeAccountChallengeGone)
	})

	t.Run("another user cannot confirm someone else's challenge", func(t *testing.T) {
		f := newFakeRepo()
		svc, _, _ := newFlowSvc(f, providers.OutcomeSuccess)
		ch := svc.StartAddAccount(ctx, biz, user, req).Value()
		assertFail(t, svc.ConfirmAddAccount(ctx, biz, uuid.New(), ConfirmAccountReq{ChallengeID: ch.ChallengeID, Code: "123456"}), CodeAccountChallengeGone)
		assertFail(t, svc.ConfirmAddAccount(ctx, uuid.New(), user, ConfirmAccountReq{ChallengeID: ch.ChallengeID, Code: "123456"}), CodeAccountChallengeGone)
		if len(f.accounts) != 0 {
			t.Fatal("nothing may be saved")
		}
	})

	t.Run("duplicate added elsewhere before confirm is rejected", func(t *testing.T) {
		f := newFakeRepo()
		svc, _, _ := newFlowSvc(f, providers.OutcomeSuccess)
		ch := svc.StartAddAccount(ctx, biz, user, req).Value()
		f.accounts[uuid.New()] = db.PayoutAccount{BusinessID: biz, BankCode: "058", AccountNumber: "0123456789"}
		assertFail(t, svc.ConfirmAddAccount(ctx, biz, user, ConfirmAccountReq{ChallengeID: ch.ChallengeID, Code: "123456"}), CodeAccountDuplicate)
		if len(f.accounts) != 1 {
			t.Fatal("the duplicate must not be saved")
		}
	})

	t.Run("resend re-emails the code for a live challenge only", func(t *testing.T) {
		f := newFakeRepo()
		svc, q, _ := newFlowSvc(f, providers.OutcomeSuccess)
		ch := svc.StartAddAccount(ctx, biz, user, req).Value()
		assertOk(t, svc.ResendAddAccountOTP(ctx, biz, user, ResendAccountReq{ChallengeID: ch.ChallengeID}), CodeAccountOTPSent)
		if len(q.sent) != 2 {
			t.Fatalf("expected a second email, got %d", len(q.sent))
		}
		assertFail(t, svc.ResendAddAccountOTP(ctx, biz, user, ResendAccountReq{ChallengeID: "nope"}), CodeAccountChallengeGone)
	})

	t.Run("flow not configured fails closed", func(t *testing.T) {
		svc := newSvc(newFakeRepo(), providers.OutcomeSuccess, 0)
		if svc.StartAddAccount(ctx, biz, user, req).IsOk() {
			t.Fatal("must not add an account without the OTP flow")
		}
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
		CodeAccountOTPSent, CodeAccountDuplicate, CodeAccountChallengeGone, CodeAccountOTPWrong,
		CodeAccountOTPTooMany, CodeAccountOTPResend,
	} {
		if seen[c.Identity] {
			t.Fatalf("duplicate code identity %s", c.Identity)
		}
		seen[c.Identity] = true
	}
}

// bankProv overrides the mock's ListBanks so ProviderBanks can be driven by a "live" list or an error.
type bankProv struct {
	*providers.MockPayment
	list []providers.Bank
	err  error
}

func (b bankProv) ListBanks(ctx context.Context, cur string) ([]providers.Bank, error) {
	return b.list, b.err
}

type staticProv struct{ p providers.PaymentProvider }

func (s staticProv) Payment(ctx context.Context) (providers.PaymentProvider, error) { return s.p, nil }

func TestProviderBanks_UsesProviderListThenFallsBack(t *testing.T) {
	ctx := context.Background()
	live := []providers.Bank{{Code: "9", Name: "Live Bank"}}
	got := ProviderBanks{Provider: staticProv{bankProv{MockPayment: providers.NewMockPayment(testLog), list: live}}, Log: testLog}.List(ctx)
	if len(got) != 1 || got[0].Code != "9" {
		t.Fatalf("expected the provider's own list, got %+v", got)
	}
	got = ProviderBanks{Provider: staticProv{bankProv{MockPayment: providers.NewMockPayment(testLog), err: context.DeadlineExceeded}}, Log: testLog}.List(ctx)
	if len(got) != len(providers.StaticBanks()) {
		t.Fatalf("expected the static fallback on provider error, got %d banks", len(got))
	}
}

func TestResolve_RejectsBankNotInProviderList(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f, providers.OutcomeSuccess, 0)
	assertFail(t, svc.Resolve(context.Background(), ResolveReq{BankCode: "nope", AccountNumber: "0123456789"}), CodeValidation)
	assertFail(t, svc.Resolve(context.Background(), ResolveReq{BankCode: "058", AccountNumber: "12"}), CodeValidation)
}

func TestPin_SetChangeAndWrongCurrent(t *testing.T) {
	svc := newSvc(newFakeRepo(), providers.OutcomeSuccess, 0)
	ctx := context.Background()
	biz := uuid.New()
	assertFail(t, svc.SetPin(ctx, biz, SetPinReq{NewPin: "12a4"}), CodePinInvalid)
	assertOk(t, svc.SetPin(ctx, biz, SetPinReq{NewPin: "4821"}), CodePinSaved)
	assertFail(t, svc.SetPin(ctx, biz, SetPinReq{CurrentPin: "0000", NewPin: "1111"}), CodePinWrong)
	assertOk(t, svc.SetPin(ctx, biz, SetPinReq{CurrentPin: "4821", NewPin: "1111"}), CodePinSaved)
	st := svc.PinStatus(ctx, biz)
	assertOk(t, st, CodePinStatus)
	if !st.Value().IsSet || st.Value().ChangedAt == nil {
		t.Fatalf("status should be set + dated, got %+v", st.Value())
	}
}

func TestRequest_AccountCoolingDown(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f, providers.OutcomeSuccess, 1_000_000)
	biz := uuid.New()
	a := f.seedAccount(biz, true)
	a.UsableFrom = time.Now().Add(2 * time.Hour)
	f.accounts[a.ID] = a
	assertFail(t, svc.Request(context.Background(), biz, RequestReq{AccountID: a.ID.String(), AmountMinor: 100_000}), CodeAccountCoolingDown)
}

// C-08: once a payout PIN is set, requesting and approving a payout need it.
func TestPayoutPin_GatesRequestAndApprove(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f, providers.OutcomeSuccess, 1_000_000)
	biz := uuid.New()
	a := f.seedAccount(biz, true)
	ctx := context.Background()
	req := RequestReq{AccountID: a.ID.String(), AmountMinor: 100_000}

	// No PIN set → unchanged behaviour.
	first := svc.Request(ctx, biz, req)
	assertOk(t, first, CodePayoutRequested)

	assertOk(t, svc.SetPin(ctx, biz, SetPinReq{NewPin: "4821"}), CodePinSaved)
	assertFail(t, svc.Request(ctx, biz, req), CodePinRequired)
	bad := req
	bad.Pin = "0000"
	assertFail(t, svc.Request(ctx, biz, bad), CodePinWrong)
	good := req
	good.Pin = "4821"
	assertOk(t, svc.Request(ctx, biz, good), CodePayoutRequested)

	id := uuid.MustParse(first.Value().ID)
	assertFail(t, svc.ApprovePayoutWithPin(ctx, biz, id, uuid.New(), ""), CodePinRequired)
	assertOk(t, svc.ApprovePayoutWithPin(ctx, biz, id, uuid.New(), "4821"), CodePayoutApproved)
}

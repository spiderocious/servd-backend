package subscription

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ============================ in-memory fake repo ============================

// fakeRepo is enough for the service's non-renewal seam tests (plans, billing, change/cancel/pause/
// resume, feature gate, EnsureTrialing). The renewal path posts to the ledger on a real pgx.Tx, so
// it is covered by the integration test, not here. Tx() on the fake tx-repo returns nil — only the
// renewal path dereferences it, and no unit test here drives that path.
type fakeRepo struct {
	plans      map[string]db.Plan // by code
	plansByID  map[uuid.UUID]db.Plan
	subs       map[uuid.UUID]db.Subscription // by business
	invoices   []db.Invoice
	events     []string
	failCreate bool
}

func newFakeRepo() *fakeRepo {
	starter := db.Plan{ID: uuid.New(), Code: "starter", Name: "Starter", Currency: "NGN",
		Prices:   `{"monthly":500000,"quarterly":1350000,"annual":5000000}`,
		Limits:   `{"staff":3,"kitchens":1}`,
		Features: `{"ai_snap":false,"csv_export":false}`, Active: true}
	pro := db.Plan{ID: uuid.New(), Code: "pro", Name: "Pro", Currency: "NGN",
		Prices:   `{"monthly":1500000,"quarterly":4050000,"annual":15000000}`,
		Limits:   `{"staff":15,"kitchens":3}`,
		Features: `{"ai_snap":true,"csv_export":true}`, Active: true}
	business := db.Plan{ID: uuid.New(), Code: "business", Name: "Business", Currency: "NGN",
		Prices:   `{"monthly":4000000,"quarterly":10800000,"annual":40000000}`,
		Limits:   `{"staff":-1,"kitchens":-1}`,
		Features: `{"ai_snap":true,"csv_export":true}`, Active: true}
	return &fakeRepo{
		plans:     map[string]db.Plan{"starter": starter, "pro": pro, "business": business},
		plansByID: map[uuid.UUID]db.Plan{starter.ID: starter, pro.ID: pro, business.ID: business},
		subs:      map[uuid.UUID]db.Subscription{},
	}
}

func (f *fakeRepo) Tx(ctx context.Context, fn func(TxRepository) error) error {
	return fn(&fakeTx{f: f})
}

func (f *fakeRepo) ListActivePlans(ctx context.Context) ([]db.Plan, error) {
	return []db.Plan{f.plans["starter"], f.plans["pro"]}, nil
}
func (f *fakeRepo) GetPlan(ctx context.Context, id uuid.UUID) (db.Plan, bool, error) {
	p, ok := f.plansByID[id]
	return p, ok, nil
}
func (f *fakeRepo) GetPlanByCode(ctx context.Context, code string) (db.Plan, bool, error) {
	p, ok := f.plans[code]
	return p, ok, nil
}
func (f *fakeRepo) GetForBusiness(ctx context.Context, businessID uuid.UUID) (db.Subscription, bool, error) {
	s, ok := f.subs[businessID]
	return s, ok, nil
}
func (f *fakeRepo) GetForBusinessPurpose(ctx context.Context, businessID uuid.UUID, purpose string) (db.Subscription, bool, error) {
	s, ok := f.subs[businessID]
	if ok && s.Purpose != "" && s.Purpose != purpose {
		return db.Subscription{}, false, nil
	}
	return s, ok, nil
}
func (f *fakeRepo) Activate(ctx context.Context, id uuid.UUID, authRef, customerRef string, remainderMinor int64, periodEnd time.Time) (db.Subscription, bool, error) {
	for bid, s := range f.subs {
		if s.ID == id && s.Status == StatusPendingSetup {
			s.Status = StatusActive
			s.CardAuthRef = &authRef
			if customerRef != "" {
				s.CardCustomerRef = &customerRef
			}
			s.RemainderMinor = remainderMinor
			s.CurrentPeriodEnd = &periodEnd
			f.subs[bid] = s
			return s, true, nil
		}
	}
	return db.Subscription{}, false, nil
}
func (f *fakeRepo) SetRemainder(ctx context.Context, id uuid.UUID, remainderMinor int64) (db.Subscription, error) {
	for bid, s := range f.subs {
		if s.ID == id {
			s.RemainderMinor = remainderMinor
			f.subs[bid] = s
			return s, nil
		}
	}
	return db.Subscription{}, nil
}
func (f *fakeRepo) SetPendingCharge(ctx context.Context, id uuid.UUID, chargeRef string) error {
	for bid, s := range f.subs {
		if s.ID == id {
			if chargeRef == "" {
				s.PendingChargeRef = nil
			} else {
				s.PendingChargeRef = &chargeRef
			}
			f.subs[bid] = s
			return nil
		}
	}
	return nil
}
func (f *fakeRepo) GetSubscription(ctx context.Context, id uuid.UUID) (db.Subscription, bool, error) {
	for _, s := range f.subs {
		if s.ID == id {
			return s, true, nil
		}
	}
	return db.Subscription{}, false, nil
}
func (f *fakeRepo) GetByCustomerRef(ctx context.Context, customerRef string) (db.Subscription, bool, error) {
	for _, s := range f.subs {
		if s.CardCustomerRef != nil && *s.CardCustomerRef == customerRef {
			return s, true, nil
		}
	}
	return db.Subscription{}, false, nil
}
func (f *fakeRepo) CreateSubscription(ctx context.Context, p db.CreateSubscriptionParams) (db.Subscription, error) {
	s := db.Subscription{
		ID: uuid.New(), BusinessID: p.BusinessID, PlanID: p.PlanID, Cycle: p.Cycle, Status: p.Status,
		Provider: p.Provider, CardAuthRef: p.CardAuthRef, TrialEndsAt: p.TrialEndsAt, CurrentPeriodEnd: p.CurrentPeriodEnd,
		Purpose: p.Purpose, CardCustomerRef: p.CardCustomerRef, RemainderMinor: p.RemainderMinor,
	}
	f.subs[p.BusinessID] = s
	return s, nil
}
func (f *fakeRepo) SetPlan(ctx context.Context, businessID, id, planID uuid.UUID, cycle string) (db.Subscription, error) {
	s := f.subs[businessID]
	s.PlanID, s.Cycle = planID, cycle
	s.CancelAtPeriodEnd = false // mirrors SetSubscriptionPlan's SQL (FLAG-18): plan change clears the scheduled cancel
	f.subs[businessID] = s
	return s, nil
}
func (f *fakeRepo) SetCardAuth(ctx context.Context, businessID, id uuid.UUID, authRef, customerRef, provider string) (db.Subscription, error) {
	s := f.subs[businessID]
	s.CardAuthRef, s.Provider = &authRef, provider
	if customerRef != "" {
		s.CardCustomerRef = &customerRef
	}
	f.subs[businessID] = s
	return s, nil
}
func (f *fakeRepo) Pause(ctx context.Context, businessID, id uuid.UUID, until *time.Time) (db.Subscription, bool, error) {
	s := f.subs[businessID]
	if s.Status != StatusActive {
		return db.Subscription{}, false, nil
	}
	s.Status, s.PausedUntil = StatusPaused, until
	f.subs[businessID] = s
	return s, true, nil
}
func (f *fakeRepo) Resume(ctx context.Context, businessID, id uuid.UUID) (db.Subscription, bool, error) {
	s := f.subs[businessID]
	if s.Status != StatusPaused {
		return db.Subscription{}, false, nil
	}
	s.Status, s.PausedUntil = StatusActive, nil
	f.subs[businessID] = s
	return s, true, nil
}
func (f *fakeRepo) ScheduleCancel(ctx context.Context, businessID, id uuid.UUID) (db.Subscription, error) {
	s := f.subs[businessID]
	s.CancelAtPeriodEnd = true
	f.subs[businessID] = s
	return s, nil
}
func (f *fakeRepo) UpdateBillingEmail(ctx context.Context, businessID uuid.UUID, email *string) (db.Subscription, bool, error) {
	s, ok := f.subs[businessID]
	if !ok {
		return db.Subscription{}, false, nil
	}
	s.BillingEmail = email
	f.subs[businessID] = s
	return s, true, nil
}
func (f *fakeRepo) ListDue(ctx context.Context, now time.Time, limit int32) ([]db.Subscription, error) {
	// Return every seeded sub that is active/past_due with a due period — enough for renewal unit tests.
	var out []db.Subscription
	for _, s := range f.subs {
		if (s.Status == StatusActive || s.Status == StatusPastDue) && s.CurrentPeriodEnd != nil && !s.CurrentPeriodEnd.After(now) {
			out = append(out, s)
		}
	}
	return out, nil
}
func (f *fakeRepo) ListInvoices(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.Invoice, error) {
	return f.invoices, nil
}
func (f *fakeRepo) GetInvoice(ctx context.Context, businessID, id uuid.UUID) (db.Invoice, bool, error) {
	for _, i := range f.invoices {
		if i.ID == id {
			return i, true, nil
		}
	}
	return db.Invoice{}, false, nil
}
func (f *fakeRepo) InvoiceBillTo(ctx context.Context, businessID, id uuid.UUID) (string, *string, error) {
	return "Test Restaurant", nil, nil
}
func (f *fakeRepo) SetInvoicePdfRef(ctx context.Context, businessID, id uuid.UUID, ref string) error {
	return nil
}

// fakeTx records enqueues; its Tx() returns nil (no renewal path runs in these tests).
type fakeTx struct{ f *fakeRepo }

func (t *fakeTx) Tx() pgx.Tx { return nil }
func (t *fakeTx) Activate(ctx context.Context, id uuid.UUID, authRef, customerRef string, remainderMinor int64, pe time.Time) (db.Subscription, bool, error) {
	return db.Subscription{}, true, nil
}
func (t *fakeTx) ZeroRemainder(ctx context.Context, id uuid.UUID) error      { return nil }
func (t *fakeTx) ClearPendingCharge(ctx context.Context, id uuid.UUID) error { return nil }
func (t *fakeTx) Renew(ctx context.Context, id uuid.UUID, pe time.Time) (db.Subscription, error) {
	return db.Subscription{}, nil
}
func (t *fakeTx) MarkPastDue(ctx context.Context, id uuid.UUID) (db.Subscription, error) {
	return db.Subscription{}, nil
}
func (t *fakeTx) CancelNow(ctx context.Context, id uuid.UUID) (db.Subscription, error) {
	return db.Subscription{}, nil
}
func (t *fakeTx) CreateInvoice(ctx context.Context, p db.CreateInvoiceParams) (db.Invoice, error) {
	return db.Invoice{}, nil
}
func (t *fakeTx) SetInvoiceStatus(ctx context.Context, id uuid.UUID, status string, paymentID *uuid.UUID, pdfRef *string) (db.Invoice, error) {
	return db.Invoice{}, nil
}
func (t *fakeTx) Enqueue(ctx context.Context, kind string, _, _ *uuid.UUID, _ any) error {
	t.f.events = append(t.f.events, kind)
	return nil
}

// fakeProvider only needs to exist for the non-renewal tests; its methods are inert. It hands out a
// MockPayment with a discard logger (not nil) — some mock methods log via logging.FromContext, which
// dereferences the logger, so a nil one would panic (e.g. CreateCardSetup, FLAG-02).
type fakeProvider struct{}

func (fakeProvider) Payment(ctx context.Context) (providers.PaymentProvider, error) {
	return providers.NewMockPayment(slog.New(slog.NewTextHandler(io.Discard, nil))), nil
}

func (fakeProvider) PaymentNamed(ctx context.Context, name string) (providers.PaymentProvider, error) {
	return providers.NewMockPayment(slog.New(slog.NewTextHandler(io.Discard, nil))), nil
}

// ============================ helpers ============================

func newSvc(f *fakeRepo) *service { return NewService(f, fakeProvider{}, nil) }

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

// seed a trialing subscription for a business on a plan code.
func (f *fakeRepo) seed(businessID uuid.UUID, planCode, status, cycle string, card bool) db.Subscription {
	p := f.plans[planCode]
	s := db.Subscription{ID: uuid.New(), BusinessID: businessID, PlanID: p.ID, Cycle: cycle, Status: status, Provider: "mock"}
	if card {
		ref := "mockauth_x"
		s.CardAuthRef = &ref
	}
	f.subs[businessID] = s
	return s
}

// ============================ tests ============================

func TestListPlans(t *testing.T) {
	svc := newSvc(newFakeRepo())
	res := svc.ListPlans(context.Background())
	assertOk(t, res, CodePlanList)
	if len(res.Value()) != 2 {
		t.Fatalf("want 2 plans, got %d", len(res.Value()))
	}
	// prices decoded from jsonb, now as Money objects (FLAG-08): {amount, currency, currencyCode}
	// per cycle, not a bare minor-unit int.
	monthly := res.Value()[0].Prices["monthly"]
	if monthly.Amount() != 500000 {
		t.Fatalf("starter monthly price = %d, want 500000", monthly.Amount())
	}
	if string(monthly.Currency()) != res.Value()[0].Currency {
		t.Fatalf("price currency %q should match the plan currency %q", monthly.Currency(), res.Value()[0].Currency)
	}
}

func TestGetBilling_NoSubscription(t *testing.T) {
	svc := newSvc(newFakeRepo())
	assertFail(t, svc.GetBilling(context.Background(), uuid.New()), CodeSubNotFound)
}

func TestGetBilling_OK(t *testing.T) {
	f := newFakeRepo()
	biz := uuid.New()
	f.seed(biz, "starter", StatusPendingSetup, CycleMonthly, false)
	res := newSvc(f).GetBilling(context.Background(), biz)
	assertOk(t, res, CodeBillingDetail)
	v := res.Value()
	if v.Plan.Code != "starter" {
		t.Fatalf("plan = %s, want starter", v.Plan.Code)
	}
	if v.Price.Amount() != 500000 {
		t.Fatalf("monthly price = %d, want 500000", v.Price.Amount())
	}
	if v.HasCard {
		t.Fatal("HasCard should be false (no card seeded)")
	}
}

// #12: the billing contact email can be set, echoed on the view, and cleared with a blank value.
func TestSetBillingContact_SetAndClear(t *testing.T) {
	f := newFakeRepo()
	biz := uuid.New()
	f.seed(biz, "starter", StatusPendingSetup, CycleMonthly, false)
	svc := newSvc(f)

	set := svc.SetBillingContact(context.Background(), biz, SetBillingContactReq{Email: "billing@diner.test"})
	assertOk(t, set, CodeBillingContactSet)
	if set.Value().BillingEmail == nil || *set.Value().BillingEmail != "billing@diner.test" {
		t.Fatalf("billingEmail should echo, got %+v", set.Value().BillingEmail)
	}

	// Clearing with a blank value nulls it.
	clr := svc.SetBillingContact(context.Background(), biz, SetBillingContactReq{Email: "  "})
	assertOk(t, clr, CodeBillingContactSet)
	if clr.Value().BillingEmail != nil {
		t.Fatalf("blank should clear billingEmail, got %+v", clr.Value().BillingEmail)
	}
}

// #12: a malformed email is rejected (validation), and a missing subscription is a 404.
func TestSetBillingContact_ValidationAndNotFound(t *testing.T) {
	f := newFakeRepo()
	biz := uuid.New()
	f.seed(biz, "starter", StatusPendingSetup, CycleMonthly, false)
	svc := newSvc(f)

	assertFail(t, svc.SetBillingContact(context.Background(), biz, SetBillingContactReq{Email: "not-an-email"}), CodeValidation)
	assertFail(t, svc.SetBillingContact(context.Background(), uuid.New(), SetBillingContactReq{Email: "a@b.com"}), CodeSubNotFound)
}

func TestChangePlan(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()

	t.Run("bad cycle", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "starter", StatusActive, CycleMonthly, true)
		assertFail(t, newSvc(f).ChangePlan(ctx, biz, ChangePlanReq{PlanCode: "pro", Cycle: "weekly"}), CodeBadCycle)
	})

	t.Run("no card on paid plan change", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "starter", StatusActive, CycleMonthly, false) // active, no card
		assertFail(t, newSvc(f).ChangePlan(ctx, biz, ChangePlanReq{PlanCode: "pro", Cycle: CycleMonthly}), CodeNoCardOnFile)
	})

	t.Run("trialing may change without a card yet", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "starter", StatusPendingSetup, CycleMonthly, false)
		assertOk(t, newSvc(f).ChangePlan(ctx, biz, ChangePlanReq{PlanCode: "pro", Cycle: CycleMonthly}), CodePlanChanged)
	})

	t.Run("already on plan", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "pro", StatusActive, CycleMonthly, true)
		assertFail(t, newSvc(f).ChangePlan(ctx, biz, ChangePlanReq{PlanCode: "pro", Cycle: CycleMonthly}), CodeAlreadyOnPlan)
	})

	t.Run("unknown plan", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "starter", StatusActive, CycleMonthly, true)
		assertFail(t, newSvc(f).ChangePlan(ctx, biz, ChangePlanReq{PlanCode: "enterprise", Cycle: CycleMonthly}), CodePlanNotFound)
	})

	t.Run("cancelled can't change", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "starter", StatusCancelled, CycleMonthly, true)
		assertFail(t, newSvc(f).ChangePlan(ctx, biz, ChangePlanReq{PlanCode: "pro", Cycle: CycleMonthly}), CodeCancelled)
	})

	// FLAG-18: an active subscription with a cancellation scheduled for period end must have that
	// cancellation cleared when the owner changes plan — picking a plan is an unambiguous "keep it",
	// and there is no uncancel endpoint, so otherwise the owner is stranded on the new plan still set
	// to cancel with no way back.
	t.Run("plan change clears a scheduled cancel", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "starter", StatusActive, CycleMonthly, true)
		s := f.subs[biz]
		s.CancelAtPeriodEnd = true // owner had scheduled a cancel first
		f.subs[biz] = s
		assertOk(t, newSvc(f).ChangePlan(ctx, biz, ChangePlanReq{PlanCode: "pro", Cycle: CycleMonthly}), CodePlanChanged)
		if f.subs[biz].CancelAtPeriodEnd {
			t.Fatal("cancel_at_period_end should be cleared after a plan change, but it is still set")
		}
	})
}

// TestInitiateCardSetup guards FLAG-02: the hosted add-card flow returns a launch URL (and, for the
// dev mock, a synchronous auth token) so the owner can add a card for recurring billing without the
// raw PAN ever touching the frontend/backend.
func TestInitiateCardSetup(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()

	t.Run("returns a hosted url for a real subscription", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "starter", StatusPendingSetup, CycleMonthly, false)
		res := newSvc(f).InitiateCardSetup(ctx, biz, "owner@shop.com")
		if !res.IsOk() {
			t.Fatalf("initiate card setup failed: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
		}
		if res.SuccessCode().Identity != CodeCardSetupInitiated.Identity {
			t.Fatalf("want %s, got %s", CodeCardSetupInitiated.Identity, res.SuccessCode().Identity)
		}
		v := res.Value()
		if v.HostedURL == "" {
			t.Fatal("expected a hosted add-card URL")
		}
		// the mock tokenizes synchronously, so a reusable auth ref comes back the FE can store via /card
		if v.AuthRef == "" {
			t.Fatal("mock should return a synchronous auth ref")
		}
	})

	t.Run("no subscription yet", func(t *testing.T) {
		f := newFakeRepo() // nothing seeded for biz
		res := newSvc(f).InitiateCardSetup(ctx, uuid.New(), "x@y.com")
		if res.IsOk() || res.Failure().Code.Identity != CodeSubNotFound.Identity {
			t.Fatalf("want sub-not-found, got %+v", res.Failure())
		}
	})
}

func TestPauseResumeStateMachine(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()

	t.Run("pause active then resume", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "pro", StatusActive, CycleMonthly, true)
		svc := newSvc(f)
		assertOk(t, svc.Pause(ctx, biz, PauseReq{Months: 2}), CodePaused)
		assertOk(t, svc.Resume(ctx, biz), CodeResumed)
	})

	t.Run("can't pause a trialing sub", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "pro", StatusPendingSetup, CycleMonthly, true)
		assertFail(t, newSvc(f).Pause(ctx, biz, PauseReq{Months: 1}), CodeNotPausable)
	})

	t.Run("can't resume a non-paused sub", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "pro", StatusActive, CycleMonthly, true)
		assertFail(t, newSvc(f).Resume(ctx, biz), CodeNotResumable)
	})

	t.Run("pause over 3 months rejected", func(t *testing.T) {
		f := newFakeRepo()
		f.seed(biz, "pro", StatusActive, CycleMonthly, true)
		assertFail(t, newSvc(f).Pause(ctx, biz, PauseReq{Months: 4}), CodeBadPause)
	})
}

func TestCancel(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()
	f := newFakeRepo()
	f.seed(biz, "pro", StatusActive, CycleMonthly, true)
	svc := newSvc(f)
	assertOk(t, svc.Cancel(ctx, biz), CodeCancelScheduled)
	if !f.subs[biz].CancelAtPeriodEnd {
		t.Fatal("cancel_at_period_end not set")
	}
	// cancelling an already-cancelled sub
	f.seed(biz, "pro", StatusCancelled, CycleMonthly, true)
	assertFail(t, svc.Cancel(ctx, biz), CodeCancelled)
}

func TestFeatureGate(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()
	f := newFakeRepo()
	f.seed(biz, "starter", StatusActive, CycleMonthly, true)
	svc := newSvc(f)

	// starter: ai_snap false, staff limit 3
	if on, _ := svc.FeatureEnabled(ctx, biz, "ai_snap"); on {
		t.Fatal("starter should not have ai_snap")
	}
	if lim, _ := svc.LimitFor(ctx, biz, "staff"); lim != 3 {
		t.Fatalf("starter staff limit = %d, want 3", lim)
	}

	// pro: ai_snap true
	f.seed(biz, "pro", StatusActive, CycleMonthly, true)
	if on, _ := svc.FeatureEnabled(ctx, biz, "ai_snap"); !on {
		t.Fatal("pro should have ai_snap")
	}

	// a business with no subscription is un-entitled, not an error
	if on, err := svc.FeatureEnabled(ctx, uuid.New(), "ai_snap"); err != nil || on {
		t.Fatalf("no-sub feature gate: on=%v err=%v", on, err)
	}
}

// A trial gets full access (top-plan entitlements) but stays on Starter for BILLING; once the trial
// window passes, or the sub is no longer trialing, the Starter gate applies again.
func TestFeatureGate_TrialGetsFullAccess(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()
	f := newFakeRepo()
	svc := newSvc(f)
	f.seed(biz, "starter", StatusPendingSetup, CycleMonthly, false)
	end := svc.now().Add(24 * time.Hour)
	sub := f.subs[biz]
	sub.TrialEndsAt = &end
	f.subs[biz] = sub

	if on, _ := svc.FeatureEnabled(ctx, biz, "ai_snap"); !on {
		t.Fatal("active trial must have ai_snap")
	}
	if lim, _ := svc.LimitFor(ctx, biz, "staff"); lim != -1 {
		t.Fatalf("active trial staff limit = %d, want -1 (unlimited)", lim)
	}
	if f.subs[biz].PlanID != f.plans["starter"].ID {
		t.Fatal("trial must remain on the starter plan for billing")
	}

	past := svc.now().Add(-time.Hour)
	sub.TrialEndsAt = &past
	f.subs[biz] = sub
	if on, _ := svc.FeatureEnabled(ctx, biz, "ai_snap"); on {
		t.Fatal("an elapsed trial must fall back to starter entitlements")
	}
	sub.TrialEndsAt = &end
	sub.Status = StatusActive
	f.subs[biz] = sub
	if on, _ := svc.FeatureEnabled(ctx, biz, "ai_snap"); on {
		t.Fatal("a non-trialing starter must not have ai_snap")
	}
}

func TestEnsureTrialingIdempotent(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()
	f := newFakeRepo()
	fixed := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	svc := newSvc(f).WithClock(func() time.Time { return fixed })

	if err := svc.EnsureTrialing(ctx, biz); err != nil {
		t.Fatalf("ensure trialing: %v", err)
	}
	got := f.subs[biz]
	if got.Status != StatusPendingSetup {
		t.Fatalf("status = %s, want trialing", got.Status)
	}
	if got.TrialEndsAt == nil || !got.TrialEndsAt.Equal(fixed.AddDate(0, 1, 0)) {
		t.Fatalf("trial_ends_at = %v, want +1 month (sprint 021)", got.TrialEndsAt)
	}
	// second call is a no-op (doesn't replace the sub)
	firstID := got.ID
	if err := svc.EnsureTrialing(ctx, biz); err != nil {
		t.Fatalf("ensure trialing 2: %v", err)
	}
	if f.subs[biz].ID != firstID {
		t.Fatal("EnsureTrialing created a second subscription")
	}
}

// code uniqueness: every code this module registers has a distinct identity (boot invariant).
func TestCodesDistinct(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range []codes.Code{
		CodePlanList, CodeBillingDetail, CodePlanChanged, CodeCancelScheduled, CodePaused, CodeResumed,
		CodeInvoiceList, CodeInvoiceDetail, CodeCardAuthSet, CodeValidation, CodeBadCycle, CodeBadPause,
		CodePlanNotFound, CodeSubNotFound, CodeInvoiceNotFound, CodeNotPausable, CodeNotResumable,
		CodeAlreadyOnPlan, CodeNoCardOnFile, CodeCancelled, CodeFeatureLocked, CodeLimitReached,
		CodeProviderDown, CodePersist,
	} {
		if seen[c.Identity] {
			t.Fatalf("duplicate code identity %s", c.Identity)
		}
		seen[c.Identity] = true
	}
}

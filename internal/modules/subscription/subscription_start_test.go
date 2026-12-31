package subscription

import (
	"context"
	"fmt"
	"testing"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// emailRejectProvider wraps the mock but fails CreateCardSetup with a provider error carrying
// EMAIL_NOT_DELIVERABLE (wrapped the same way the Bachs client wraps it), so the service's mapping to a
// clean 422 is testable without a live provider.
type emailRejectProvider struct{ *providers.MockPayment }

func (p emailRejectProvider) CreateCardSetup(ctx context.Context, req providers.CardSetupReq) (providers.CardSetupResult, error) {
	return providers.CardSetupResult{}, fmt.Errorf("bachs: create customer: %w",
		providers.NewProviderErrorForTest("bachs", 400, "EMAIL_NOT_DELIVERABLE"))
}

type emailRejectProviderSel struct{ p providers.PaymentProvider }

func (s emailRejectProviderSel) Payment(ctx context.Context) (providers.PaymentProvider, error) {
	return s.p, nil
}
func (s emailRejectProviderSel) PaymentNamed(ctx context.Context, name string) (providers.PaymentProvider, error) {
	return s.p, nil
}


// These exercise Start's pre-transaction validation + lookup logic (the branches that return before
// any repo.Tx / wallet post). The synchronous-activate path and the renewal/remainder/dunning paths
// touch a real pgx.Tx (wallet.Post) and are covered by the integration suite, not here.

func TestStart_RejectsChargeNowAboveTotal(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	biz := uuid.New()
	r := svc.Start(context.Background(), biz, StartSubscriptionReq{
		Purpose: PurposePlatformPlan, PlanCode: "starter", Cycle: CycleMonthly,
		ChargeNow: money.New(200000, money.NGN), TotalAmount: money.New(100000, money.NGN),
	})
	assertFail(t, r, CodeValidation)
}

func TestStart_RejectsBadCycle(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	r := svc.Start(context.Background(), uuid.New(), StartSubscriptionReq{
		Purpose: PurposePlatformPlan, PlanCode: "starter", Cycle: "weekly",
		ChargeNow: money.New(0, money.NGN), TotalAmount: money.New(100000, money.NGN),
	})
	assertFail(t, r, CodeValidation)
}

func TestStart_RejectsUnknownPlan(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	r := svc.Start(context.Background(), uuid.New(), StartSubscriptionReq{
		Purpose: PurposePlatformPlan, PlanCode: "enterprise-xl", Cycle: CycleMonthly,
		ChargeNow: money.New(0, money.NGN), TotalAmount: money.New(100000, money.NGN),
	})
	assertFail(t, r, CodeValidation)
}

func TestStart_RejectsZeroTotal(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	r := svc.Start(context.Background(), uuid.New(), StartSubscriptionReq{
		Purpose: PurposePlatformPlan, PlanCode: "starter", Cycle: CycleMonthly,
		ChargeNow: money.New(0, money.NGN), TotalAmount: money.New(0, money.NGN),
	})
	assertFail(t, r, CodeValidation)
}

func TestStart_RejectsDuplicatePurpose(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	biz := uuid.New()
	// an existing platform_plan subscription blocks a second Start for the same purpose.
	s := f.seed(biz, "starter", StatusActive, CycleMonthly, true)
	s.Purpose = PurposePlatformPlan
	f.subs[biz] = s
	r := svc.Start(context.Background(), biz, StartSubscriptionReq{
		Purpose: PurposePlatformPlan, PlanCode: "starter", Cycle: CycleMonthly,
		ChargeNow: money.New(0, money.NGN), TotalAmount: money.New(100000, money.NGN),
	})
	assertFail(t, r, CodeAlreadyOnPlan)
}

// EnsureTrialing now creates a pending_setup subscription (not 'trialing') with a 14-day grace window,
// and is idempotent (a second call is a no-op).
func TestEnsureTrialing_CreatesPendingSetupAndIsIdempotent(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	biz := uuid.New()
	if err := svc.EnsureTrialing(context.Background(), biz); err != nil {
		t.Fatalf("EnsureTrialing: %v", err)
	}
	got := f.subs[biz]
	if got.Status != StatusPendingSetup {
		t.Fatalf("status = %s, want pending_setup", got.Status)
	}
	if got.Purpose != PurposePlatformPlan {
		t.Fatalf("purpose = %q, want platform_plan", got.Purpose)
	}
	if got.TrialEndsAt == nil {
		t.Fatal("a grace window (trial_ends_at) must be set")
	}
	id := got.ID
	if err := svc.EnsureTrialing(context.Background(), biz); err != nil {
		t.Fatalf("second EnsureTrialing: %v", err)
	}
	if f.subs[biz].ID != id {
		t.Fatal("EnsureTrialing must be idempotent (no new subscription)")
	}
}

// A pending_setup subscription within its grace window is entitled to the top-tier plan (identity's
// "14-day trial" expressed as a consumer choice, not a module status).
func TestEntitlement_GraceWindowGrantsTopTier(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	biz := uuid.New()
	if err := svc.EnsureTrialing(context.Background(), biz); err != nil {
		t.Fatalf("EnsureTrialing: %v", err)
	}
	// Seeded on starter (ai_snap:false), but the grace window entitles the business plan (ai_snap:true).
	on, err := svc.FeatureEnabled(context.Background(), biz, "ai_snap")
	if err != nil {
		t.Fatalf("FeatureEnabled: %v", err)
	}
	if !on {
		t.Fatal("a pending_setup subscription in its grace window must be entitled to ai_snap (top tier)")
	}
}

// InitiateCardSetup maps a provider EMAIL_NOT_DELIVERABLE to a clean 422 on the email field, not a
// generic provider-down (sprint 016 — surfaced by the live run).
func TestInitiateCardSetup_UndeliverableEmailIsCleanValidation(t *testing.T) {
	f := newFakeRepo()
	biz := uuid.New()
	s := f.seed(biz, "starter", StatusPendingSetup, CycleMonthly, false)
	s.Purpose = PurposePlatformPlan
	f.subs[biz] = s
	mock := providers.NewMockPayment(nil)
	svc := NewService(f, emailRejectProviderSel{p: emailRejectProvider{mock}}, nil)

	r := svc.InitiateCardSetup(context.Background(), biz, "owner@nope.invalid")
	assertFail(t, r, CodeBillingEmailUndeliverable)
	if r.Failure().Fields["email"] == "" {
		t.Fatal("the failure must carry a field error on 'email'")
	}
}

// ---- Sprint 022 stage 0 (F-029): the owner route never trusts a client-supplied price ----

func TestOwnerStartRequest_PriceComesFromThePlan(t *testing.T) {
	plan := db.Plan{Code: "business", Currency: "NGN", Prices: `{"monthly": 2500000, "annual": 25000000}`}
	req := ownerStartRequest(plan, CycleMonthly, "o@x.test", "ref-1")
	if req.TotalAmount.Amount() != 2500000 || req.ChargeNow.Amount() != 2500000 {
		t.Fatalf("total/charge-now = %d/%d, want the plan's monthly price 2500000/2500000", req.TotalAmount.Amount(), req.ChargeNow.Amount())
	}
	if req.Purpose != PurposePlatformPlan || req.PlanCode != "business" {
		t.Fatalf("purpose/plan = %s/%s, want platform_plan/business", req.Purpose, req.PlanCode)
	}
	annual := ownerStartRequest(plan, CycleAnnual, "o@x.test", "ref-2")
	if annual.TotalAmount.Amount() != 25000000 {
		t.Fatalf("annual total = %d, want 25000000", annual.TotalAmount.Amount())
	}
}

func TestStartForOwner_RejectsOtherPurposes(t *testing.T) {
	svc := newSvc(newFakeRepo())
	r := svc.StartForOwner(context.Background(), uuid.New(), OwnerStartReq{Purpose: "addon_sms", PlanCode: "starter", Cycle: CycleMonthly})
	assertFail(t, r, CodeValidation)
}

func TestStartForOwner_RejectsUnknownPlanAndBadCycle(t *testing.T) {
	svc := newSvc(newFakeRepo())
	assertFail(t, svc.StartForOwner(context.Background(), uuid.New(), OwnerStartReq{PlanCode: "nope", Cycle: CycleMonthly}), CodeValidation)
	assertFail(t, svc.StartForOwner(context.Background(), uuid.New(), OwnerStartReq{PlanCode: "starter", Cycle: "weekly"}), CodeValidation)
}

func TestStartForOwner_RejectsUnpricedCycle(t *testing.T) {
	f := newFakeRepo()
	f.plans["starter"] = db.Plan{Code: "starter", Currency: "NGN", Prices: `{"monthly": 1000000}`}
	svc := newSvc(f)
	assertFail(t, svc.StartForOwner(context.Background(), uuid.New(), OwnerStartReq{PlanCode: "starter", Cycle: CycleAnnual}), CodeValidation)
}

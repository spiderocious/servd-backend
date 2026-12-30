package subscription

import (
	"context"
	"fmt"
	"testing"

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

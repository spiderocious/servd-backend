package identity

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Sprint 022 stage 0 (F-037): the mandatory checkout in onboarding must be proved by the server. A client
// used to mark the `plan` step done with POST /auth/onboarding/advance and then complete onboarding (and
// receive the owner hand-off code) without ever buying or starting a subscription.

// stubBilling is the onboarding BillingSeam. hasPlan is what the subscription module would answer.
type stubBilling struct{ hasPlan bool }

func (stubBilling) ListPlans(ctx context.Context) ([]OnboardingPlan, error) { return nil, nil }
func (stubBilling) StartSubscription(ctx context.Context, biz uuid.UUID, plan, cycle, email string) (string, error) {
	return "https://pay.test/hosted", nil
}
func (b stubBilling) HasPlatformPlan(ctx context.Context, biz uuid.UUID) (bool, error) {
	return b.hasPlan, nil
}

type onboardingKit struct {
	svc   *service
	repo  *fakeRepo
	token string
	biz   uuid.UUID
}

func newOnboardingKit(t *testing.T, billing BillingSeam) onboardingKit {
	t.Helper()
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc := newHandoffService(repo, otp, newFakeAuthCodes())
	svc.billing = billing
	seedOwner(t, svc, otp, "owner@shop.com")
	ident, ok, err := repo.FindIdentityByEmail(context.Background(), "owner@shop.com")
	if err != nil || !ok {
		t.Fatalf("identity not found: %v", err)
	}
	biz := repo.users[ownerID(t, repo, "owner@shop.com")].BusinessID
	if err := repo.CreateOnboardingProgress(context.Background(), biz); err != nil {
		t.Fatalf("seed progress: %v", err)
	}
	tok, _, err := svc.issuer.MintIdentity(ident.ID)
	if err != nil {
		t.Fatalf("mint identity token: %v", err)
	}
	return onboardingKit{svc: svc, repo: repo, token: tok, biz: biz}
}

func TestAdvanceOnboarding_ClientCannotMarkCheckoutDone(t *testing.T) {
	k := newOnboardingKit(t, stubBilling{hasPlan: false})
	res := k.svc.AdvanceOnboarding(context.Background(), OnboardingAdvanceInput{IdentityToken: k.token, BusinessID: k.biz.String(), Step: "plan"})
	if res.IsOk() {
		t.Fatalf("advancing the plan step from the client must be refused")
	}
	for _, s := range k.repo.onboarding[k.biz].StepsDone {
		if s == "plan" {
			t.Fatalf("`plan` must not have been recorded as done")
		}
	}
}

func TestAdvanceOnboarding_OtherStepsStillWork(t *testing.T) {
	k := newOnboardingKit(t, stubBilling{})
	res := k.svc.AdvanceOnboarding(context.Background(), OnboardingAdvanceInput{IdentityToken: k.token, BusinessID: k.biz.String(), Step: "profile"})
	if !res.IsOk() {
		t.Fatalf("advancing the profile step should work: %+v", res.Failure())
	}
}

func TestCompleteOnboarding_RefusedWithoutARealSubscription(t *testing.T) {
	k := newOnboardingKit(t, stubBilling{hasPlan: false})
	// a forged or stale flag: `plan` is in the done list but the subscription module has nothing
	if _, err := k.repo.SetOnboardingProgress(context.Background(), k.biz, "payout", []string{"profile", "location", "plan"}, nil); err != nil {
		t.Fatalf("seed forged flag: %v", err)
	}
	res := k.svc.CompleteOnboarding(context.Background(), OnboardingCompleteInput{IdentityToken: k.token, BusinessID: k.biz.String()})
	if res.IsOk() || res.Failure().Code.Identity != CodeOnboardingCheckoutRequired.Identity {
		t.Fatalf("complete without a subscription: want %s, got ok=%v %+v", CodeOnboardingCheckoutRequired.Identity, res.IsOk(), res.Failure())
	}
}

func TestCompleteOnboarding_SucceedsWithARealSubscription(t *testing.T) {
	k := newOnboardingKit(t, stubBilling{hasPlan: true})
	if _, err := k.repo.SetOnboardingProgress(context.Background(), k.biz, "payout", []string{"profile", "location", "plan"}, nil); err != nil {
		t.Fatalf("seed progress: %v", err)
	}
	res := k.svc.CompleteOnboarding(context.Background(), OnboardingCompleteInput{IdentityToken: k.token, BusinessID: k.biz.String()})
	if !res.IsOk() || res.Value().Code == "" {
		t.Fatalf("complete with a subscription should mint the hand-off code: %+v", res.Failure())
	}
}

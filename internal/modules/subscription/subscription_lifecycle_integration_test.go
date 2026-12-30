//go:build integration

// Sprint 016 — the general subscription module's full lifecycle against a live Postgres + the mock
// provider (which tokenizes + charges ChargeNow synchronously, like a provider that returns a card
// inline). Proves: Start(chargeNow==total) activates immediately and posts the setup charge to the
// wallet; Start(chargeNow<total) activates and the remainder is collected on the first renewal, then
// never again; the money always lands in platform subscription_revenue (never a business wallet); the
// ledger stays balanced throughout; EnsureTrialing creates a pending_setup grace window that the
// renewal scheduler does NOT charge (no card). Wallet balances are the source of truth.
package subscription

import (
	"context"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

// readSubRevenue is the platform subscription_revenue balance (where every subscription charge lands).
func readSubRevenue(t *testing.T, h *testinfra.Harness) money.Money {
	t.Helper()
	m, err := wallet.NewReader(h.Pool).OwnerBalance(context.Background(), wallet.Platform(), wallet.KindSubscriptionRevenue, money.NGN)
	if err != nil {
		t.Fatalf("read subscription_revenue: %v", err)
	}
	return m
}

// forceDueOn sets a subscription's current_period_end to a specific past day so the next
// RunDueRenewals picks it up. The renewal journal is keyed on the period-start DAY (ref format
// "sub-<id>-YYYYMMDD"), so forcing two renewals must use DISTINCT days or the second post is correctly
// deduped as an idempotent replay (the invariant that stops a double-charge on one period). Real
// monthly periods are naturally distinct; tests pass distinct offsets to mirror that.
func forceDueOn(t *testing.T, h *testinfra.Harness, subID uuid.UUID, daysAgo int) {
	t.Helper()
	end := time.Now().AddDate(0, 0, -daysAgo)
	if _, err := h.Pool.Exec(context.Background(),
		`UPDATE subscriptions SET current_period_end=$2 WHERE id=$1`, subID, end); err != nil {
		t.Fatalf("forceDueOn: %v", err)
	}
}

// assertBalanced fails if the wallet ledger has any imbalanced journal.
func assertBalanced(t *testing.T, h *testinfra.Harness) {
	t.Helper()
	if im, _ := wallet.NewReader(h.Pool).ImbalanceCount(context.Background()); im != 0 {
		t.Fatalf("ledger imbalance=%d, want 0", im)
	}
}

func TestLifecycle_StartFullPrice_ActivatesAndPostsSetupCharge(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeSuccess)
	biz := seedBusiness(t, h)

	before := readSubRevenue(t, h)
	// chargeNow == totalAmount: an ordinary paid subscription, nothing deferred.
	res := svc.Start(ctx, biz, StartSubscriptionReq{
		Purpose: PurposePlatformPlan, PlanCode: "pro", Cycle: CycleMonthly,
		ChargeNow: money.New(1500000, money.NGN), TotalAmount: money.New(1500000, money.NGN), Email: "o@x.com",
	})
	if !res.IsOk() {
		t.Fatalf("Start failed: %s", res.Failure().Code.Identity)
	}
	out := res.Value()
	if out.Status != StatusActive {
		t.Fatalf("mock charges synchronously → status should be active, got %q", out.Status)
	}

	var status, authRef, custRef string
	var remainder int64
	h.Pool.QueryRow(ctx, `SELECT status, COALESCE(card_auth_ref,''), COALESCE(card_customer_ref,''), remainder_minor
		FROM subscriptions WHERE id=$1`, uuid.MustParse(out.SubscriptionID)).Scan(&status, &authRef, &custRef, &remainder)
	if status != StatusActive || authRef == "" || custRef == "" || remainder != 0 {
		t.Fatalf("row wrong: status=%s auth=%q cust=%q remainder=%d", status, authRef, custRef, remainder)
	}

	if gain := readSubRevenue(t, h).Amount() - before.Amount(); gain != 1500000 {
		t.Fatalf("subscription_revenue gained %d, want 1500000", gain)
	}
	if av, _ := wallet.NewReader(h.Pool).Available(ctx, biz, money.NGN); av.Amount() != 0 {
		t.Fatalf("business available = %d, must be 0 (a subscription charge never touches it)", av.Amount())
	}
	assertBalanced(t, h)

	var chargeKind string
	h.Pool.QueryRow(ctx, `SELECT COALESCE(charge_kind,'') FROM invoices WHERE subscription_id=$1 ORDER BY created_at LIMIT 1`,
		uuid.MustParse(out.SubscriptionID)).Scan(&chargeKind)
	if chargeKind != ChargeKindSetup {
		t.Fatalf("first invoice charge_kind=%q, want setup", chargeKind)
	}
}

func TestLifecycle_StartPartial_RemainderCollectedOnFirstRenewalThenNeverAgain(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeSuccess)
	biz := seedBusiness(t, h)

	before := readSubRevenue(t, h)
	// chargeNow ₦5000 of a ₦15000 total (pro monthly) → ₦10000 remainder.
	res := svc.Start(ctx, biz, StartSubscriptionReq{
		Purpose: PurposePlatformPlan, PlanCode: "pro", Cycle: CycleMonthly,
		ChargeNow: money.New(500000, money.NGN), TotalAmount: money.New(1500000, money.NGN), Email: "o@x.com",
	})
	if !res.IsOk() {
		t.Fatalf("Start: %s", res.Failure().Code.Identity)
	}
	subID := uuid.MustParse(res.Value().SubscriptionID)

	if gain := readSubRevenue(t, h).Amount() - before.Amount(); gain != 500000 {
		t.Fatalf("setup charge = %d, want 500000", gain)
	}
	var remainder int64
	h.Pool.QueryRow(ctx, `SELECT remainder_minor FROM subscriptions WHERE id=$1`, subID).Scan(&remainder)
	if remainder != 1000000 {
		t.Fatalf("remainder = %d, want 1000000", remainder)
	}

	// first renewal charges price (₦15000) + remainder (₦10000) = ₦25000. Distinct period day (40d ago).
	forceDueOn(t, h, subID, 40)
	beforeRenew := readSubRevenue(t, h)
	if _, err := svc.RunDueRenewals(ctx, 10); err != nil {
		t.Fatalf("RunDueRenewals: %v", err)
	}
	if gain := readSubRevenue(t, h).Amount() - beforeRenew.Amount(); gain != 2500000 {
		t.Fatalf("first renewal charge = %d, want 2500000 (price+remainder)", gain)
	}
	h.Pool.QueryRow(ctx, `SELECT remainder_minor FROM subscriptions WHERE id=$1`, subID).Scan(&remainder)
	if remainder != 0 {
		t.Fatalf("remainder after first renewal = %d, want 0", remainder)
	}

	// second renewal charges only the period price (₦15000). Distinct period day (10d ago) so its
	// journal key differs from the first — a same-day repeat would (correctly) dedupe to a no-op.
	forceDueOn(t, h, subID, 10)
	beforeSecond := readSubRevenue(t, h)
	if _, err := svc.RunDueRenewals(ctx, 10); err != nil {
		t.Fatalf("RunDueRenewals 2: %v", err)
	}
	if gain := readSubRevenue(t, h).Amount() - beforeSecond.Amount(); gain != 1500000 {
		t.Fatalf("second renewal charge = %d, want 1500000 (price only)", gain)
	}
	assertBalanced(t, h)
}

func TestLifecycle_EnsureTrialing_GraceWindowNotChargedByScheduler(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeSuccess)
	biz := seedBusiness(t, h)

	if err := svc.EnsureTrialing(ctx, biz); err != nil {
		t.Fatalf("EnsureTrialing: %v", err)
	}
	var subID uuid.UUID
	var status string
	h.Pool.QueryRow(ctx, `SELECT id, status FROM subscriptions WHERE business_id=$1`, biz).Scan(&subID, &status)
	if status != StatusPendingSetup {
		t.Fatalf("status=%s want pending_setup", status)
	}
	before := readSubRevenue(t, h)
	forceDueOn(t, h, subID, 1)
	if _, err := svc.RunDueRenewals(ctx, 10); err != nil {
		t.Fatalf("RunDueRenewals: %v", err)
	}
	if gain := readSubRevenue(t, h).Amount() - before.Amount(); gain != 0 {
		t.Fatalf("a pending_setup grace-window sub must NOT be charged, revenue moved by %d", gain)
	}
}

// verifyOnlyProvider wraps the mock: ChargeAuthorization ERRORS (so if a parked renewal wrongly
// re-charges, the test fails), but VerifyCharge reports success — so a renewal with a PARKED in-flight
// charge finalizes by RE-VERIFYING, never re-charging (sprint 016 hardening).
type verifyOnlyProvider struct{ *providers.MockPayment }

func (verifyOnlyProvider) ChargeAuthorization(ctx context.Context, req providers.AuthChargeReq) (providers.ChargeResult, error) {
	return providers.ChargeResult{}, context.Canceled // any error: a re-charge must NOT happen
}
func (verifyOnlyProvider) VerifyCharge(ctx context.Context, ref string) (providers.ChargeResult, error) {
	return providers.ChargeResult{ProviderRef: ref, Status: "successful"}, nil
}

type verifyOnlySel struct{ p providers.PaymentProvider }

func (s verifyOnlySel) Payment(ctx context.Context) (providers.PaymentProvider, error) { return s.p, nil }
func (s verifyOnlySel) PaymentNamed(ctx context.Context, name string) (providers.PaymentProvider, error) {
	return s.p, nil
}

func TestHardening_ParkedCharge_ReVerifiesWithoutRecharging(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	mock := providers.NewMockPayment(testLog)
	svc := NewService(NewRepo(h.Pool), verifyOnlySel{p: verifyOnlyProvider{mock}}, testLog)
	biz := seedBusiness(t, h)

	// an active sub with a card AND a PARKED in-flight charge, due now.
	plan, _, _ := svc.repo.GetPlanByCode(ctx, "pro")
	past := time.Now().Add(-time.Hour)
	authRef, custRef, parked := "pm_card", "cust_x", "ch_parked_42"
	sub, err := svc.repo.CreateSubscription(ctx, db.CreateSubscriptionParams{
		BusinessID: biz, PlanID: plan.ID, Cycle: CycleMonthly, Status: StatusActive, Provider: "mock",
		Purpose: PurposePlatformPlan, CardAuthRef: &authRef, CurrentPeriodEnd: &past,
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}
	// stash the card customer + park the in-flight charge directly (as a prior tick would have)
	if _, err := svc.repo.SetCardAuth(ctx, biz, sub.ID, authRef, custRef, "mock"); err != nil {
		t.Fatalf("set card: %v", err)
	}
	if err := svc.repo.SetPendingCharge(ctx, sub.ID, parked); err != nil {
		t.Fatalf("park charge: %v", err)
	}

	before := readSubRevenue(t, h)
	if _, err := svc.RunDueRenewals(ctx, 10); err != nil {
		t.Fatalf("RunDueRenewals: %v", err)
	}
	// the renewal must have finalized by RE-VERIFYING the parked charge (ChargeAuthorization errors, so
	// if it had re-charged, no revenue would move and the sub would not advance).
	if gain := readSubRevenue(t, h).Amount() - before.Amount(); gain != 1500000 {
		t.Fatalf("parked-charge renewal revenue gain = %d, want 1500000 (re-verified, not re-charged)", gain)
	}
	var status, pending string
	h.Pool.QueryRow(ctx, `SELECT status, COALESCE(pending_charge_ref,'') FROM subscriptions WHERE id=$1`, sub.ID).Scan(&status, &pending)
	if status != StatusActive || pending != "" {
		t.Fatalf("after finalize: status=%s pending=%q (want active + cleared)", status, pending)
	}
	assertBalanced(t, h)
}

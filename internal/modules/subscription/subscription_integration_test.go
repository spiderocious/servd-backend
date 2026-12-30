//go:build integration

// Subscription integration tests prove the billing paths against a live Postgres + the mock payment
// provider: the Servd-owned renewal scheduler (RFC §6e) charges the stored card-auth, advances the
// period, writes a PAID invoice, and posts a BALANCED subscription-charge journal — all in one tx and
// idempotent on the period ref; a failed charge flips to past_due and writes a FAILED invoice; and
// the dunning limit cancels. Plans are migration-seeded reference data the harness keeps. Behind the
// `integration` tag.
package subscription

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

var testLog = slog.New(slog.NewTextHandler(io.Discard, nil))

type staticProvider struct{ p providers.PaymentProvider }

func (s staticProvider) Payment(ctx context.Context) (providers.PaymentProvider, error) {
	return s.p, nil
}

// PaymentNamed returns the same mock regardless of name — these tests run one provider at a time, and
// the pinning fix is exercised by name-mismatch behaviour in dedicated cases.
func (s staticProvider) PaymentNamed(ctx context.Context, name string) (providers.PaymentProvider, error) {
	return s.p, nil
}

func seedBusiness(t *testing.T, h *testinfra.Harness) uuid.UUID {
	t.Helper()
	var biz uuid.UUID
	if err := h.Pool.QueryRow(context.Background(),
		`INSERT INTO businesses (name, slug) VALUES ('Sub Diner','sub-diner') RETURNING id`).Scan(&biz); err != nil {
		t.Fatalf("seed business: %v", err)
	}
	return biz
}

// liveService builds the subscription service over the live pool + a scriptable mock provider.
func liveService(h *testinfra.Harness, out providers.Outcome) *service {
	mock := providers.NewMockPayment(testLog)
	mock.Script(out)
	return NewService(NewRepo(h.Pool), staticProvider{p: mock}, testLog)
}

// makeDueSub creates a subscription whose current_period_end is already past, with a card attached,
// so the renewal scheduler will pick it up immediately.
func makeDueSub(t *testing.T, h *testinfra.Harness, svc *service, biz uuid.UUID, card bool) db.Subscription {
	t.Helper()
	ctx := context.Background()
	plan, found, err := svc.repo.GetPlanByCode(ctx, "pro")
	if err != nil || !found {
		t.Fatalf("get pro plan: found=%v err=%v", found, err)
	}
	past := time.Now().Add(-time.Hour)
	var cardRef *string
	if card {
		r := "mockauth_test"
		cardRef = &r
	}
	// A due subscription must be ACTIVE (or past_due) now that 'trialing' is gone and ListDue selects
	// only active/past_due (sprint 016). The renewal scheduler picks it up because current_period_end is
	// already past. purpose defaults to platform_plan.
	sub, err := svc.repo.CreateSubscription(ctx, db.CreateSubscriptionParams{
		BusinessID: biz, PlanID: plan.ID, Cycle: CycleMonthly, Status: StatusActive,
		Provider: "mock", CardAuthRef: cardRef, TrialEndsAt: &past, CurrentPeriodEnd: &past,
		Purpose: PurposePlatformPlan,
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}
	return sub
}

func TestIntegration_Renewal_ChargesAdvancesAndPostsBalancedLedger(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeSuccess)
	biz := seedBusiness(t, h)
	sub := makeDueSub(t, h, svc, biz, true)

	n, err := svc.RunDueRenewals(ctx, 100)
	if err != nil {
		t.Fatalf("run renewals: %v", err)
	}
	if n != 1 {
		t.Fatalf("renewed=%d want 1", n)
	}

	// subscription now active with an advanced period and cleared trial
	var status string
	var periodEnd time.Time
	var trialEnds *time.Time
	h.Pool.QueryRow(ctx, `SELECT status, current_period_end, trial_ends_at FROM subscriptions WHERE id=$1`, sub.ID).
		Scan(&status, &periodEnd, &trialEnds)
	if status != StatusActive {
		t.Fatalf("status=%s want active", status)
	}
	if !periodEnd.After(time.Now()) {
		t.Fatalf("period not advanced into the future: %v", periodEnd)
	}
	if trialEnds != nil {
		t.Fatalf("trial_ends_at should be cleared, got %v", trialEnds)
	}

	// a PAID invoice for the pro monthly price (1_500_000)
	var invCount int
	var amount int64
	var invStatus string
	h.Pool.QueryRow(ctx, `SELECT count(*), coalesce(max(amount_minor),0), coalesce(max(status),'') FROM invoices WHERE subscription_id=$1`, sub.ID).
		Scan(&invCount, &amount, &invStatus)
	if invCount != 1 || amount != 1_500_000 || invStatus != "paid" {
		t.Fatalf("invoice count=%d amount=%d status=%s want 1/1500000/paid", invCount, amount, invStatus)
	}

	// #13: the invoice snapshots the plan + cycle it was for (so billing history labels each row).
	var planCode, planName, cycle *string
	h.Pool.QueryRow(ctx, `SELECT plan_code, plan_name, cycle FROM invoices WHERE subscription_id=$1`, sub.ID).
		Scan(&planCode, &planName, &cycle)
	if planCode == nil || *planCode != "pro" || cycle == nil || *cycle != CycleMonthly || planName == nil || *planName == "" {
		t.Fatalf("invoice plan snapshot wrong: code=%v name=%v cycle=%v", planCode, planName, cycle)
	}

	// the ledger stays balanced and a subscription_charge journal exists
	r := wallet.NewReader(h.Pool)
	if im, _ := r.ImbalanceCount(ctx); im != 0 {
		t.Fatalf("ledger imbalance=%d want 0", im)
	}
	var chargeJournals int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM journals WHERE kind='subscription_charge' AND business_id=$1`, biz).Scan(&chargeJournals)
	if chargeJournals != 1 {
		t.Fatalf("subscription_charge journals=%d want 1", chargeJournals)
	}

	// THE sprint-015 bug fix (RFC §3f): a subscription charge is Servd billing the RESTAURANT — the money
	// must land in the platform subscription_revenue wallet and must NEVER touch the business's own
	// available balance (the old code wrongly credited business available / platform_fee). Assert both.
	if sr, _ := r.OwnerBalance(ctx, wallet.Platform(), wallet.KindSubscriptionRevenue, money.NGN); sr.Amount() <= 0 {
		t.Fatalf("platform subscription_revenue=%d, want the charged amount (>0)", sr.Amount())
	}
	if av, _ := r.Available(ctx, biz, money.NGN); av.Amount() != 0 {
		t.Fatalf("business available=%d after a subscription charge, want 0 — a renewal must not touch the restaurant's balance", av.Amount())
	}

	// renewed + invoice.paid events enqueued
	var ev int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE kind IN ($1,$2)`, EventSubRenewed, EventInvoicePaid).Scan(&ev)
	if ev != 2 {
		t.Fatalf("renewal events=%d want 2", ev)
	}

	// a second scheduler pass does nothing (the period is now in the future)
	if n2, _ := svc.RunDueRenewals(ctx, 100); n2 != 0 {
		t.Fatalf("second pass renewed=%d want 0", n2)
	}
}

func TestIntegration_Renewal_FailedChargeGoesPastDue(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeFailure) // the card charge fails
	biz := seedBusiness(t, h)
	sub := makeDueSub(t, h, svc, biz, true)

	if _, err := svc.RunDueRenewals(ctx, 100); err != nil {
		t.Fatalf("run renewals: %v", err)
	}
	var status string
	var failed int32
	h.Pool.QueryRow(ctx, `SELECT status, failed_charges FROM subscriptions WHERE id=$1`, sub.ID).Scan(&status, &failed)
	if status != StatusPastDue {
		t.Fatalf("status=%s want past_due", status)
	}
	if failed != 1 {
		t.Fatalf("failed_charges=%d want 1", failed)
	}
	// a FAILED invoice was written, and no charge journal (no money moved)
	var invStatus string
	h.Pool.QueryRow(ctx, `SELECT status FROM invoices WHERE subscription_id=$1`, sub.ID).Scan(&invStatus)
	if invStatus != "failed" {
		t.Fatalf("invoice status=%s want failed", invStatus)
	}
	var chargeJournals int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM journals WHERE kind='subscription_charge' AND business_id=$1`, biz).Scan(&chargeJournals)
	if chargeJournals != 0 {
		t.Fatalf("charge journals=%d want 0 on a failed charge", chargeJournals)
	}
	if im, _ := wallet.NewReader(h.Pool).ImbalanceCount(ctx); im != 0 {
		t.Fatalf("ledger imbalance=%d want 0", im)
	}
}

func TestIntegration_Renewal_PendingChargeDefersNotFinalizes(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	// Poll-first: a PENDING card-auth charge (and a pending re-verify) must NOT finalize the renewal.
	svc := liveService(h, providers.OutcomePending)
	biz := seedBusiness(t, h)
	sub := makeDueSub(t, h, svc, biz, true)

	if _, err := svc.RunDueRenewals(ctx, 100); err != nil {
		t.Fatalf("run renewals: %v", err)
	}
	// still trialing/due — NOT advanced, NOT past_due (a pending charge is neither paid nor failed).
	var status string
	var failed int32
	h.Pool.QueryRow(ctx, `SELECT status, failed_charges FROM subscriptions WHERE id=$1`, sub.ID).Scan(&status, &failed)
	if failed != 0 {
		t.Fatalf("a pending charge must not increment dunning: failed_charges=%d", failed)
	}
	// no invoice (neither paid nor failed) and no charge journal — nothing was finalized.
	var invCount, chargeJournals int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM invoices WHERE subscription_id=$1`, sub.ID).Scan(&invCount)
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM journals WHERE kind='subscription_charge' AND business_id=$1`, biz).Scan(&chargeJournals)
	if invCount != 0 || chargeJournals != 0 {
		t.Fatalf("pending charge must write no invoice/journal: invoices=%d journals=%d", invCount, chargeJournals)
	}
	if im, _ := wallet.NewReader(h.Pool).ImbalanceCount(ctx); im != 0 {
		t.Fatalf("ledger imbalance=%d want 0", im)
	}
}

func TestIntegration_Renewal_NoCardGoesPastDueWithoutChargeAttempt(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeSuccess) // provider would succeed, but there's no card
	biz := seedBusiness(t, h)
	sub := makeDueSub(t, h, svc, biz, false) // no card

	if _, err := svc.RunDueRenewals(ctx, 100); err != nil {
		t.Fatalf("run renewals: %v", err)
	}
	var status string
	h.Pool.QueryRow(ctx, `SELECT status FROM subscriptions WHERE id=$1`, sub.ID).Scan(&status)
	if status != StatusPastDue {
		t.Fatalf("status=%s want past_due (no card)", status)
	}
}

func TestIntegration_Renewal_DunningCancels(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeFailure)
	biz := seedBusiness(t, h)
	sub := makeDueSub(t, h, svc, biz, true)

	// push failed_charges to one below the cancel threshold, so the next failure cancels.
	if _, err := h.Pool.Exec(ctx, `UPDATE subscriptions SET failed_charges=$1 WHERE id=$2`,
		maxFailedChargesBeforeCancel-1, sub.ID); err != nil {
		t.Fatalf("seed failed_charges: %v", err)
	}
	if _, err := svc.RunDueRenewals(ctx, 100); err != nil {
		t.Fatalf("run renewals: %v", err)
	}
	var status string
	h.Pool.QueryRow(ctx, `SELECT status FROM subscriptions WHERE id=$1`, sub.ID).Scan(&status)
	if status != StatusCancelled {
		t.Fatalf("status=%s want cancelled after dunning limit", status)
	}
	var ev int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE kind=$1`, EventSubCancelled).Scan(&ev)
	if ev != 1 {
		t.Fatalf("cancelled events=%d want 1", ev)
	}
}

func TestIntegration_EnsureTrialing_SeedsStarterTrial(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeSuccess)
	biz := seedBusiness(t, h)

	if err := svc.EnsureTrialing(ctx, biz); err != nil {
		t.Fatalf("ensure trialing: %v", err)
	}
	var status, planCode string
	h.Pool.QueryRow(ctx, `
		SELECT s.status, p.code FROM subscriptions s JOIN plans p ON p.id=s.plan_id WHERE s.business_id=$1`, biz).
		Scan(&status, &planCode)
	if status != StatusPendingSetup || planCode != "starter" {
		t.Fatalf("status=%s plan=%s want pending_setup/starter", status, planCode)
	}
	// idempotent: a second call doesn't add a second subscription (unique index would also guard it)
	if err := svc.EnsureTrialing(ctx, biz); err != nil {
		t.Fatalf("ensure trialing 2: %v", err)
	}
	var count int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM subscriptions WHERE business_id=$1`, biz).Scan(&count)
	if count != 1 {
		t.Fatalf("subscription count=%d want 1", count)
	}
}

func TestIntegration_ChangePlan_PersistsAndGates(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	svc := liveService(h, providers.OutcomeSuccess)
	biz := seedBusiness(t, h)

	if err := svc.EnsureTrialing(ctx, biz); err != nil {
		t.Fatalf("ensure trialing: %v", err)
	}
	// A trialing business gets full access (note-2 #41) even though its plan row is Starter.
	if on, _ := svc.FeatureEnabled(ctx, biz, "ai_snap"); !on {
		t.Fatal("an active trial must have ai_snap")
	}
	res := svc.ChangePlan(ctx, biz, ChangePlanReq{PlanCode: "pro", Cycle: CycleAnnual})
	if !res.IsOk() {
		t.Fatalf("change plan: %s", res.Failure().Code.Identity)
	}
	if res.Value().Plan.Code != "pro" || res.Value().Cycle != CycleAnnual {
		t.Fatalf("after change: plan=%s cycle=%s", res.Value().Plan.Code, res.Value().Cycle)
	}
	if on, _ := svc.FeatureEnabled(ctx, biz, "ai_snap"); !on {
		t.Fatal("pro should have ai_snap after upgrade")
	}
}

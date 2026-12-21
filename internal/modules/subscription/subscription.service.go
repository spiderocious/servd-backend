package subscription

import (
	"context"
	"log/slog"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/ledger"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

type service struct {
	repo     Repository
	provider Provider
	log      *slog.Logger
	now      func() time.Time // injectable clock for deterministic renewal tests
}

func NewService(repo Repository, provider Provider, log *slog.Logger) *service {
	return &service{repo: repo, provider: provider, log: log, now: time.Now}
}

// WithClock swaps the clock (tests only).
func (s *service) WithClock(now func() time.Time) *service { s.now = now; return s }

// refOrProviderRef picks the provider's own ref for a follow-up VerifyCharge when it returned one,
// else our reference (providers that key on our reference, e.g. Paystack, verify by it).
func refOrProviderRef(ourRef, providerRef string) string {
	if providerRef != "" {
		return providerRef
	}
	return ourRef
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// ============================ plans ============================

func (s *service) ListPlans(ctx context.Context) httpx.ServiceResult[[]PlanView] {
	plans, err := s.repo.ListActivePlans(ctx)
	if err != nil {
		return persist[[]PlanView]("list plans", err)
	}
	out := make([]PlanView, 0, len(plans))
	for _, p := range plans {
		out = append(out, toPlanView(p))
	}
	return httpx.Ok(out, CodePlanList)
}

// ============================ billing summary ============================

func (s *service) GetBilling(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BillingView] {
	sub, plan, found, err := s.load(ctx, businessID)
	if err != nil {
		return persist[BillingView]("load subscription", err)
	}
	if !found {
		return fail[BillingView](CodeSubNotFound)
	}
	return httpx.Ok(toBillingView(sub, plan), CodeBillingDetail)
}

// SetBillingContact sets or clears the billing contact email (#12). A blank email clears it; a
// non-blank one must look like an email. The updated billing view is returned so the client needn't
// refetch.
func (s *service) SetBillingContact(ctx context.Context, businessID uuid.UUID, req SetBillingContactReq) httpx.ServiceResult[BillingView] {
	var email *string
	if e := strings.TrimSpace(req.Email); e != "" {
		if !looksLikeEmail(e) {
			return failFields[BillingView](CodeValidation, map[string]string{"email": "enter a valid email"})
		}
		email = &e
	}
	sub, found, err := s.repo.UpdateBillingEmail(ctx, businessID, email)
	if err != nil {
		return persist[BillingView]("update billing email", err)
	}
	if !found {
		return fail[BillingView](CodeSubNotFound)
	}
	plan, pfound, err := s.repo.GetPlan(ctx, sub.PlanID)
	if err != nil || !pfound {
		return persist[BillingView]("load plan", err)
	}
	return httpx.Ok(toBillingView(sub, plan), CodeBillingContactSet)
}

// looksLikeEmail is a minimal shape check (one @, non-empty local + domain, a dot in the domain).
// Deliverability is proven by sending, not by a regex; this just rejects obvious garbage.
func looksLikeEmail(s string) bool {
	at := strings.IndexByte(s, '@')
	if at <= 0 || at == len(s)-1 {
		return false
	}
	domain := s[at+1:]
	return !strings.ContainsAny(s, " \t\r\n") && strings.Contains(domain, ".") && domain[len(domain)-1] != '.'
}

// load resolves a business's subscription + its plan in one place.
func (s *service) load(ctx context.Context, businessID uuid.UUID) (db.Subscription, db.Plan, bool, error) {
	sub, found, err := s.repo.GetForBusiness(ctx, businessID)
	if err != nil || !found {
		return db.Subscription{}, db.Plan{}, found, err
	}
	plan, pfound, err := s.repo.GetPlan(ctx, sub.PlanID)
	if err != nil || !pfound {
		return sub, db.Plan{}, false, err
	}
	return sub, plan, true, nil
}

// ============================ change plan ============================

// ChangePlan switches plan/cycle. A card must be on file (the first real charge recurs on it), and
// the subscription must not be hard-cancelled. The new price applies from the next period. If the
// subscription had a cancellation scheduled for period end (cancel_at_period_end), choosing a new
// plan clears it (FLAG-18) — picking a plan is an unambiguous "keep it", and there is no separate
// uncancel endpoint, so otherwise the owner would be stuck on the new plan still set to cancel.
func (s *service) ChangePlan(ctx context.Context, businessID uuid.UUID, req ChangePlanReq) httpx.ServiceResult[BillingView] {
	cycle := strings.TrimSpace(req.Cycle)
	if !validCycle(cycle) {
		return fail[BillingView](CodeBadCycle)
	}
	sub, _, found, err := s.load(ctx, businessID)
	if err != nil {
		return persist[BillingView]("load subscription", err)
	}
	if !found {
		return fail[BillingView](CodeSubNotFound)
	}
	if sub.Status == StatusCancelled {
		return fail[BillingView](CodeCancelled)
	}
	newPlan, pfound, err := s.repo.GetPlanByCode(ctx, strings.TrimSpace(req.PlanCode))
	if err != nil {
		return persist[BillingView]("get plan", err)
	}
	if !pfound {
		return fail[BillingView](CodePlanNotFound)
	}
	if sub.PlanID == newPlan.ID && sub.Cycle == cycle {
		return fail[BillingView](CodeAlreadyOnPlan)
	}
	// a paid plan needs a card on file (trial is the one grace window without a charge yet).
	if (sub.CardAuthRef == nil || *sub.CardAuthRef == "") && sub.Status != StatusTrialing {
		return fail[BillingView](CodeNoCardOnFile)
	}

	updated, err := s.repo.SetPlan(ctx, businessID, sub.ID, newPlan.ID, cycle)
	if err != nil {
		return persist[BillingView]("set plan", err)
	}
	// announce the change (worker emails the owner); best-effort within its own tx.
	_ = s.repo.Tx(ctx, func(tr TxRepository) error {
		bid := businessID
		return tr.Enqueue(ctx, EventSubPlanChanged, &bid, nil, subEventPayload{
			SubscriptionID: updated.ID.String(), Status: updated.Status, PlanCode: newPlan.Code,
		})
	})
	return httpx.Ok(toBillingView(updated, newPlan), CodePlanChanged)
}

// ============================ set card ============================

// SetCard stores the card-authorization reference the renewal scheduler recurs on (RFC §6e). We
// never store the PAN — only the provider's auth token reference.
func (s *service) SetCard(ctx context.Context, businessID uuid.UUID, req SetCardReq) httpx.ServiceResult[BillingView] {
	authRef := strings.TrimSpace(req.AuthRef)
	if authRef == "" {
		return failFields[BillingView](CodeValidation, map[string]string{"authRef": "required"})
	}
	sub, _, found, err := s.load(ctx, businessID)
	if err != nil {
		return persist[BillingView]("load subscription", err)
	}
	if !found {
		return fail[BillingView](CodeSubNotFound)
	}
	prov := strings.TrimSpace(req.Provider)
	if prov == "" {
		prov = sub.Provider
	}
	updated, err := s.repo.SetCardAuth(ctx, businessID, sub.ID, authRef, prov)
	if err != nil {
		return persist[BillingView]("set card", err)
	}
	plan, _, _ := s.repo.GetPlan(ctx, updated.PlanID)
	return httpx.Ok(toBillingView(updated, plan), CodeCardAuthSet)
}

// InitiateCardSetup opens a hosted add-card session (FLAG-02). The owner subscription checkout needs
// a card ON FILE for recurring renewal, not a one-time hosted charge — so the frontend launches the
// returned hostedUrl, the owner enters their card on the provider's own tokenizing page (raw PAN/CVV
// never touch the frontend or backend), and the provider yields a reusable auth token that is then
// stored via SetCard (synchronously here for the dev mock; via a card-setup webhook for real PSPs).
func (s *service) InitiateCardSetup(ctx context.Context, businessID uuid.UUID, email string) httpx.ServiceResult[CardSetupView] {
	if _, _, found, err := s.load(ctx, businessID); err != nil {
		return httpx.Err[CardSetupView](httpx.NewFailure(CodePersist).WithDiagnostic("load subscription: " + err.Error()))
	} else if !found {
		return httpx.Err[CardSetupView](httpx.NewFailure(CodeSubNotFound))
	}
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return httpx.Err[CardSetupView](httpx.NewFailure(CodeProviderDown).WithDiagnostic("select provider: " + err.Error()))
	}
	ref := "setup-" + businessID.String() + "-" + s.now().UTC().Format("20060102150405")
	res, err := prov.CreateCardSetup(ctx, providers.CardSetupReq{
		Reference: ref, Email: strings.TrimSpace(email),
		Metadata: map[string]string{"businessId": businessID.String()},
	})
	if err != nil {
		return httpx.Err[CardSetupView](httpx.NewFailure(CodeProviderDown).WithDiagnostic("card setup: " + err.Error()))
	}
	return httpx.Ok(CardSetupView{
		HostedURL: res.HostedURL, Reference: res.Reference, AuthRef: res.AuthRef,
	}, CodeCardSetupInitiated)
}

// ============================ cancel ============================

// Cancel schedules cancellation at period end (RFC §3g.v — access continues until the period ends).
func (s *service) Cancel(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BillingView] {
	sub, _, found, err := s.load(ctx, businessID)
	if err != nil {
		return persist[BillingView]("load subscription", err)
	}
	if !found {
		return fail[BillingView](CodeSubNotFound)
	}
	if sub.Status == StatusCancelled {
		return fail[BillingView](CodeCancelled)
	}
	updated, err := s.repo.ScheduleCancel(ctx, businessID, sub.ID)
	if err != nil {
		return persist[BillingView]("schedule cancel", err)
	}
	plan, _, _ := s.repo.GetPlan(ctx, updated.PlanID)
	return httpx.Ok(toBillingView(updated, plan), CodeCancelScheduled)
}

// ============================ pause / resume ============================

// Pause pauses an active subscription for 1..3 whole months (RFC §3g.v).
func (s *service) Pause(ctx context.Context, businessID uuid.UUID, req PauseReq) httpx.ServiceResult[BillingView] {
	months := req.Months
	if months < 1 {
		months = 1
	}
	if months > maxPauseMonths {
		return fail[BillingView](CodeBadPause)
	}
	sub, _, found, err := s.load(ctx, businessID)
	if err != nil {
		return persist[BillingView]("load subscription", err)
	}
	if !found {
		return fail[BillingView](CodeSubNotFound)
	}
	until := s.now().AddDate(0, months, 0)
	updated, ok, err := s.repo.Pause(ctx, businessID, sub.ID, &until)
	if err != nil {
		return persist[BillingView]("pause", err)
	}
	if !ok {
		return fail[BillingView](CodeNotPausable) // wasn't active
	}
	plan, _, _ := s.repo.GetPlan(ctx, updated.PlanID)
	return httpx.Ok(toBillingView(updated, plan), CodePaused)
}

// Resume reactivates a paused subscription (RFC §3g.v).
func (s *service) Resume(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BillingView] {
	sub, _, found, err := s.load(ctx, businessID)
	if err != nil {
		return persist[BillingView]("load subscription", err)
	}
	if !found {
		return fail[BillingView](CodeSubNotFound)
	}
	updated, ok, err := s.repo.Resume(ctx, businessID, sub.ID)
	if err != nil {
		return persist[BillingView]("resume", err)
	}
	if !ok {
		return fail[BillingView](CodeNotResumable) // wasn't paused
	}
	plan, _, _ := s.repo.GetPlan(ctx, updated.PlanID)
	return httpx.Ok(toBillingView(updated, plan), CodeResumed)
}

// ============================ invoices ============================

func (s *service) ListInvoices(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]InvoiceView] {
	rows, err := s.repo.ListInvoices(ctx, businessID, 100)
	if err != nil {
		return persist[[]InvoiceView]("list invoices", err)
	}
	out := make([]InvoiceView, 0, len(rows))
	for _, i := range rows {
		out = append(out, toInvoiceView(i))
	}
	return httpx.Ok(out, CodeInvoiceList)
}

func (s *service) GetInvoice(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[InvoiceView] {
	inv, found, err := s.repo.GetInvoice(ctx, businessID, id)
	if err != nil {
		return persist[InvoiceView]("get invoice", err)
	}
	if !found {
		return fail[InvoiceView](CodeInvoiceNotFound)
	}
	return httpx.Ok(toInvoiceView(inv), CodeInvoiceDetail)
}

// ============================ feature gate (Service seam) ============================

// trialEntitlementPlan is the plan whose features/limits an active trial is entitled to.
//
// TEMPORARY product decision (note-2 #41): a trial gets FULL access — everything the top plan has —
// so onboarding features (AI-Snap, …) work for brand-new businesses. This resolves ENTITLEMENTS only:
// the subscription row stays on Starter, so the renewal worker still bills the Starter price when
// the trial ends (moving the trial onto Pro would have charged the Pro price). The long-term fix is
// a permission-based system where a trial is a plan with expiring permissions (#41).
const trialEntitlementPlan = "business"

// entitlementPlan resolves the plan the feature gate/limits should read: the top plan during an
// active trial, otherwise the subscription's own plan. found=false ⇒ un-entitled.
func (s *service) entitlementPlan(ctx context.Context, businessID uuid.UUID) (db.Plan, bool, error) {
	sub, plan, found, err := s.load(ctx, businessID)
	if err != nil || !found {
		return db.Plan{}, false, err
	}
	trialActive := sub.Status == StatusTrialing && (sub.TrialEndsAt == nil || s.now().Before(*sub.TrialEndsAt))
	if trialActive {
		if top, ok, err := s.repo.GetPlanByCode(ctx, trialEntitlementPlan); err != nil {
			return db.Plan{}, false, err
		} else if ok {
			return top, true, nil
		}
	}
	return plan, true, nil
}

// FeatureEnabled reports whether the business's plan includes a feature. A business with no
// subscription (shouldn't happen post-signup) is treated as un-entitled, not an error.
func (s *service) FeatureEnabled(ctx context.Context, businessID uuid.UUID, feature string) (bool, error) {
	plan, found, err := s.entitlementPlan(ctx, businessID)
	if err != nil || !found {
		return false, err
	}
	return decodeBoolMap(plan.Features)[feature], nil
}

// LimitFor returns the plan limit for a key; -1 means unlimited. A missing key returns 0 (deny).
func (s *service) LimitFor(ctx context.Context, businessID uuid.UUID, key string) (int64, error) {
	plan, found, err := s.entitlementPlan(ctx, businessID)
	if err != nil || !found {
		return 0, err
	}
	limits := decodeInt64Map(plan.Limits)
	if v, ok := limits[key]; ok {
		return v, nil
	}
	return 0, nil
}

// ============================ signup hook ============================

// EnsureTrialing gives a brand-new business a 14-day trialing subscription on Starter, once. The
// trial has a card-required flow at signup, but EnsureTrialing itself only creates the record — the
// card is attached via SetCard. Idempotent: a business that already has a subscription is a no-op.
func (s *service) EnsureTrialing(ctx context.Context, businessID uuid.UUID) error {
	if _, found, err := s.repo.GetForBusiness(ctx, businessID); err != nil {
		return err
	} else if found {
		return nil
	}
	plan, found, err := s.repo.GetPlanByCode(ctx, "starter")
	if err != nil {
		return err
	}
	if !found {
		return nil // plans not seeded — nothing to attach (shouldn't happen)
	}
	trialEnds := s.now().AddDate(0, 0, trialDays)
	_, err = s.repo.CreateSubscription(ctx, db.CreateSubscriptionParams{
		BusinessID: businessID, PlanID: plan.ID, Cycle: CycleMonthly, Status: StatusTrialing,
		Provider: "mock", TrialEndsAt: &trialEnds, CurrentPeriodEnd: &trialEnds,
	})
	return err
}

// ============================ renewal scheduler (worker) ============================

// RunDueRenewals charges every due subscription and advances it (RFC §6e). Called on a ticker by
// cmd/worker. Each subscription is handled independently; one failure never blocks the batch.
// Returns the number processed.
func (s *service) RunDueRenewals(ctx context.Context, batch int32) (int, error) {
	now := s.now()
	due, err := s.repo.ListDue(ctx, now, batch)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, sub := range due {
		if err := s.renewOne(ctx, sub); err != nil {
			logging.FromContext(ctx, s.log).Error("renewal failed",
				"subscription", sub.ID.String(), "err", err.Error())
			continue
		}
		n++
	}
	return n, nil
}

// renewOne charges the stored card, then advances the period + writes a paid invoice + posts the
// subscription-charge to the ledger, all in one tx. A failed charge flips to past_due and writes a
// failed invoice; after too many failures the subscription is cancelled (dunning, RFC §6e.iv).
func (s *service) renewOne(ctx context.Context, sub db.Subscription) error {
	plan, pfound, err := s.repo.GetPlan(ctx, sub.PlanID)
	if err != nil {
		return err
	}
	if !pfound {
		return nil
	}
	price := priceForCycle(plan, sub.Cycle)
	periodStart := s.now()
	if sub.CurrentPeriodEnd != nil {
		periodStart = *sub.CurrentPeriodEnd
	}
	newEnd := periodEnd(periodStart, sub.Cycle)

	// No card yet (trial ending without a card attached) → straight to past_due, no charge attempt.
	if sub.CardAuthRef == nil || *sub.CardAuthRef == "" {
		return s.markChargeFailed(ctx, sub, plan, price, periodStart, newEnd, "no card on file")
	}

	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return err
	}
	ref := "sub-" + sub.ID.String() + "-" + periodStart.UTC().Format("20060102")
	res, err := prov.ChargeAuthorization(ctx, providers.AuthChargeReq{
		Reference: ref, AuthRef: *sub.CardAuthRef, Amount: price,
	})
	if err != nil || res.Status == "failed" {
		reason := "charge failed"
		if err != nil {
			reason = err.Error()
		}
		return s.markChargeFailed(ctx, sub, plan, price, periodStart, newEnd, reason)
	}

	// Poll-first: never finalize a renewal before the charge is CONFIRMED successful. Some PSPs
	// settle a card-auth charge asynchronously and return "pending" — re-verify by the same ref, and
	// if it is still not successful, DEFER (don't advance the period, don't write a paid invoice):
	// the subscription stays due and the next renewal tick re-checks. A pending charge is never
	// treated as paid.
	if res.Status != "successful" {
		verified, verr := prov.VerifyCharge(ctx, refOrProviderRef(ref, res.ProviderRef))
		if verr != nil || verified.Status != "successful" {
			logging.FromContext(ctx, s.log).Info("renewal charge not yet confirmed — deferring to next tick",
				"subscription", sub.ID.String(), "status", res.Status)
			return nil // leave it due; the next tick retries. Not a failure (no dunning increment).
		}
	}

	// success: advance + paid invoice + ledger post, idempotent on the period ref.
	return s.repo.Tx(ctx, func(tr TxRepository) error {
		renewed, err := tr.Renew(ctx, sub.ID, newEnd)
		if err != nil {
			return err
		}
		inv, err := tr.CreateInvoice(ctx, db.CreateInvoiceParams{
			SubscriptionID: sub.ID, BusinessID: sub.BusinessID, AmountMinor: price.Amount(),
			Currency: string(price.Currency()), PeriodStart: periodStart, PeriodEnd: newEnd, Status: "paid",
			PlanCode: &plan.Code, PlanName: &plan.Name, Cycle: &sub.Cycle, // #13 snapshot
		})
		if err != nil {
			return err
		}
		// ledger: the business pays Servd — debit available, credit platform_fee (our revenue).
		if _, err := ledger.Post(ctx, tr.Tx(), ledger.Spec{
			BusinessID: sub.BusinessID, Kind: ledger.KindSubscriptionCharge,
			IdempotencyKey: "sub:" + ref, Memo: "subscription " + plan.Code + " " + sub.Cycle,
			Lines: []ledger.Entry{
				ledger.Debit(ledger.AccountAvailable, price),
				ledger.Credit(ledger.AccountPlatformFee, price),
			},
		}); err != nil {
			return err
		}
		bid := sub.BusinessID
		if err := tr.Enqueue(ctx, EventInvoicePaid, &bid, nil, invoiceEventPayload{
			InvoiceID: inv.ID.String(), SubscriptionID: sub.ID.String(), Status: "paid",
			AmountMinor: price.Amount(), Currency: string(price.Currency()),
		}); err != nil {
			return err
		}
		return tr.Enqueue(ctx, EventSubRenewed, &bid, nil, subEventPayload{
			SubscriptionID: sub.ID.String(), Status: renewed.Status, PlanCode: plan.Code,
			CurrentPeriodEnd: iso(newEnd),
		})
	})
}

// markChargeFailed records a failed invoice and flips the subscription to past_due (or cancels it
// once the dunning limit is hit). One tx.
func (s *service) markChargeFailed(ctx context.Context, sub db.Subscription, plan db.Plan,
	price money.Money, periodStart, periodEnd time.Time, reason string) error {
	return s.repo.Tx(ctx, func(tr TxRepository) error {
		if _, err := tr.CreateInvoice(ctx, db.CreateInvoiceParams{
			SubscriptionID: sub.ID, BusinessID: sub.BusinessID, AmountMinor: price.Amount(),
			Currency: string(price.Currency()), PeriodStart: periodStart, PeriodEnd: periodEnd, Status: "failed",
			PlanCode: &plan.Code, PlanName: &plan.Name, Cycle: &sub.Cycle, // #13 snapshot
		}); err != nil {
			return err
		}
		bid := sub.BusinessID
		// dunning: after the limit, cancel; otherwise past_due.
		if sub.FailedCharges+1 >= maxFailedChargesBeforeCancel {
			cancelled, err := tr.CancelNow(ctx, sub.ID)
			if err != nil {
				return err
			}
			return tr.Enqueue(ctx, EventSubCancelled, &bid, nil, subEventPayload{
				SubscriptionID: sub.ID.String(), Status: cancelled.Status, PlanCode: plan.Code,
			})
		}
		pd, err := tr.MarkPastDue(ctx, sub.ID)
		if err != nil {
			return err
		}
		return tr.Enqueue(ctx, EventSubPastDue, &bid, nil, subEventPayload{
			SubscriptionID: sub.ID.String(), Status: pd.Status, PlanCode: plan.Code,
			FailedCharges: pd.FailedCharges,
		})
	})
}

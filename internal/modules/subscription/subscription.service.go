package subscription

import (
	"errors"
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/pdf"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// Sentinel errors for client-fixable onboarding-checkout inputs. The identity onboarding seam maps these
// to a 400 body-validation (BUG-04 fix), distinct from a 500 server-fault for a real provider/DB failure.
var (
	ErrUnknownPlan            = errors.New("subscription: unknown plan")
	ErrInvalidCycle           = errors.New("subscription: invalid billing cycle")
	ErrCycleNotPriced         = errors.New("subscription: plan is not priced for this cycle")
	ErrBillingEmailUndeliverable = errors.New("subscription: billing email cannot receive mail")
)

type service struct {
	repo     Repository
	provider Provider
	storage  StorageResolver // worker/api-time object store for invoice PDFs; nil ⇒ downloads unavailable
	log      *slog.Logger
	now      func() time.Time // injectable clock for deterministic renewal tests
}

func NewService(repo Repository, provider Provider, log *slog.Logger) *service {
	return &service{repo: repo, provider: provider, log: log, now: time.Now}
}

// WithClock swaps the clock (tests only).
func (s *service) WithClock(now func() time.Time) *service { s.now = now; return s }

// WithStorage wires the object store used to render/cache/serve invoice PDFs (composition root). The
// resolver reads the globally-selected BlobStorage impl at call time, so a runtime admin switch takes
// effect without a restart.
func (s *service) WithStorage(r StorageResolver) *service { s.storage = r; return s }

// refOrProviderRef picks the provider's own ref for a follow-up VerifyCharge when it returned one,
// else our reference (providers that key on our reference, e.g. Paystack, verify by it).
func refOrProviderRef(ourRef, providerRef string) string {
	if providerRef != "" {
		return providerRef
	}
	return ourRef
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }

// cardSetupFailure maps a known, actionable provider error from CreateCardSetup to a clean typed
// failure (sprint 016). Today the one actionable case is a billing email the provider won't accept
// because its domain can't receive mail — a 422 on the email field, not a provider-down. Returns nil
// when the error isn't one we specially handle (the caller falls back to provider-down).
func cardSetupFailure[T any](err error) *httpx.ServiceResult[T] {
	if providers.ProviderErrorCode(err) == "EMAIL_NOT_DELIVERABLE" {
		r := httpx.Err[T](httpx.NewFailure(CodeBillingEmailUndeliverable).WithFields(map[string]string{"email": "cannot receive mail"}))
		return &r
	}
	return nil
}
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
	// a paid plan needs a card on file (pending_setup is the one grace window before the card lands).
	if (sub.CardAuthRef == nil || *sub.CardAuthRef == "") && sub.Status != StatusPendingSetup {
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
	updated, err := s.repo.SetCardAuth(ctx, businessID, sub.ID, authRef, strings.TrimSpace(req.CustomerRef), prov)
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
	sub, plan, found, err := s.load(ctx, businessID)
	if err != nil {
		return httpx.Err[CardSetupView](httpx.NewFailure(CodePersist).WithDiagnostic("load subscription: " + err.Error()))
	} else if !found {
		return httpx.Err[CardSetupView](httpx.NewFailure(CodeSubNotFound))
	}
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return httpx.Err[CardSetupView](httpx.NewFailure(CodeProviderDown).WithDiagnostic("select provider: " + err.Error()))
	}
	// A card-on-file is established by charging the first bill now (sprint 016): some providers (Bachs)
	// have no zero-amount NGN card-save, so the card is saved WHILE paying the plan's current price. The
	// subscription's ChargeNow == the full period price here (an ordinary paid subscription — no
	// deferred remainder); providers that tokenize for free simply treat it as the first charge.
	ref := "setup-" + businessID.String() + "-" + s.now().UTC().Format("20060102150405")
	res, err := prov.CreateCardSetup(ctx, providers.CardSetupReq{
		Reference: ref, Email: strings.TrimSpace(email), ChargeNow: priceForCycle(plan, sub.Cycle),
		Metadata: map[string]string{"businessId": businessID.String(), "subscriptionId": sub.ID.String()},
	})
	if err != nil {
		if f := cardSetupFailure[CardSetupView](err); f != nil {
			return *f
		}
		return httpx.Err[CardSetupView](httpx.NewFailure(CodeProviderDown).WithDiagnostic("card setup: " + err.Error()))
	}
	// Stash the synchronously-known customer id (Bachs cust_...) so the payment_method.saved webhook only
	// needs to add the pm_... when the owner completes the hosted checkout.
	if res.CustomerRef != "" {
		if _, serr := s.repo.SetCardAuth(ctx, businessID, sub.ID, res.AuthRef, res.CustomerRef, prov.Name()); serr != nil {
			return httpx.Err[CardSetupView](httpx.NewFailure(CodePersist).WithDiagnostic("stash customer ref: " + serr.Error()))
		}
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

// vatRateBips is the Nigerian VAT rate in basis points (7.5%). Subscription prices are quoted
// VAT-inclusive, so the invoice splits the stored total into subtotal + VAT for display. When
// multi-currency/other tax regimes land this becomes a config lookup; it's isolated here.
const vatRateBips = 750

// splitVATInclusive divides a VAT-inclusive total (minor units) into its subtotal and VAT parts.
// total = subtotal + vat, vat = round(total * rate / (10000 + rate)). Integer math, no floats.
func splitVATInclusive(totalMinor int64) (subtotal, vat int64) {
	vat = (totalMinor*vatRateBips + (10000+vatRateBips)/2) / (10000 + vatRateBips)
	return totalMinor - vat, vat
}

// InvoicePDF renders (or re-serves) the invoice as a branded PDF: it loads the invoice, builds the
// document, stores it in object storage under a deterministic ref, caches that ref on the invoice so
// a repeat download re-presigns the same object, and returns a short-lived download URL. Owner-scoped
// (tenant mismatch ⇒ not-found, never a cross-tenant leak).
func (s *service) InvoicePDF(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[InvoicePdfView] {
	if s.storage == nil {
		return fail[InvoicePdfView](CodeStorageUnavailable)
	}
	inv, found, err := s.repo.GetInvoice(ctx, businessID, id)
	if err != nil {
		return persist[InvoicePdfView]("get invoice", err)
	}
	if !found {
		return fail[InvoicePdfView](CodeInvoiceNotFound)
	}
	store, err := s.storage.Storage(ctx)
	if err != nil {
		s.log.Warn("invoice pdf: resolve storage", "err", err.Error())
		return fail[InvoicePdfView](CodeStorageUnavailable)
	}

	// Deterministic, tenant-scoped ref. The object is immutable once an invoice is paid, so caching by
	// ref is safe; an "open" invoice re-renders on each download (its state can still change).
	ref := "invoices/" + businessID.String() + "/" + inv.ID.String() + ".pdf"
	filename := "servd-invoice-" + shortRef(inv.ID) + ".pdf"

	needsRender := inv.PdfRef == nil || *inv.PdfRef == "" || inv.Status != "paid"
	if needsRender {
		businessName, billingEmail, berr := s.repo.InvoiceBillTo(ctx, businessID, id)
		if berr != nil {
			return persist[InvoicePdfView]("invoice bill-to", berr)
		}
		doc, derr := pdf.BuildInvoice(s.buildInvoiceData(inv, businessName, billingEmail))
		if derr != nil {
			return persist[InvoicePdfView]("render invoice pdf", derr)
		}
		if err := store.PutObject(ctx, ref, "application/pdf", doc); err != nil {
			s.log.Warn("invoice pdf: store", "err", err.Error())
			return fail[InvoicePdfView](CodeStorageUnavailable)
		}
		if err := s.repo.SetInvoicePdfRef(ctx, businessID, id, ref); err != nil {
			// Non-fatal: the object is stored and downloadable; we just failed to cache the ref.
			s.log.Warn("invoice pdf: cache ref", "err", err.Error())
		}
	}

	url, err := store.PresignDownload(ctx, ref, 15*time.Minute)
	if err != nil {
		s.log.Warn("invoice pdf: presign", "err", err.Error())
		return fail[InvoicePdfView](CodeStorageUnavailable)
	}
	return httpx.Ok(InvoicePdfView{DownloadURL: url, Filename: filename, ContentType: "application/pdf"}, CodeInvoicePdfReady)
}

// buildInvoiceData maps a db.Invoice (+ bill-to) onto the pdf package's typed InvoiceData, formatting
// every value to final display text and splitting the VAT-inclusive total.
func (s *service) buildInvoiceData(inv db.Invoice, businessName string, billingEmail *string) pdf.InvoiceData {
	cur := money.Currency(inv.Currency)
	subtotal, vat := splitVATInclusive(inv.AmountMinor)

	planName := "Subscription"
	if inv.PlanName != nil && *inv.PlanName != "" {
		planName = *inv.PlanName
	}
	if inv.Cycle != nil && *inv.Cycle != "" {
		planName += " — " + cycleLabel(*inv.Cycle)
	}

	data := pdf.InvoiceData{
		Number:       "SRV-" + shortRef(inv.ID),
		Status:       inv.Status,
		IssuedAt:     inv.CreatedAt,
		BusinessName: businessName,
		PlanName:     planName,
		PeriodLabel:  humanRange(inv.PeriodStart, inv.PeriodEnd),
		Subtotal:     fmtMoney(money.New(subtotal, cur)),
		VatLabel:     "VAT (7.5%)",
		VatAmount:    fmtMoney(money.New(vat, cur)),
		Total:        fmtMoney(money.New(inv.AmountMinor, cur)),
	}
	if billingEmail != nil {
		data.BillingEmail = *billingEmail
	}
	if inv.Status == "paid" {
		paid := inv.CreatedAt
		data.PaidAt = &paid
		data.NextRenewal = inv.PeriodEnd.Format("2 January 2006")
	}
	return data
}

// shortRef renders the first segment of a UUID as an uppercase invoice suffix (stable, readable).
func shortRef(id uuid.UUID) string {
	s := strings.ToUpper(id.String())
	if i := strings.IndexByte(s, '-'); i > 0 {
		return s[:i]
	}
	return s
}

// cycleLabel turns a billing cycle code into a display word.
func cycleLabel(cycle string) string {
	switch cycle {
	case "monthly":
		return "Monthly"
	case "quarterly":
		return "Quarterly"
	case "annual", "yearly":
		return "Annual"
	default:
		return strings.Title(cycle) //nolint:staticcheck // display-only, ASCII cycle codes
	}
}

// humanRange formats a billing period as "2 Jan – 1 Feb 2027".
func humanRange(from, to time.Time) string {
	from, to = from.UTC(), to.UTC()
	if from.Year() == to.Year() {
		return from.Format("2 Jan") + " – " + to.Format("2 Jan 2006")
	}
	return from.Format("2 Jan 2006") + " – " + to.Format("2 Jan 2006")
}

// fmtMoney renders Money for the PDF as "NGN 25,000" (the maroto core font has no ₦ glyph, so the
// printed invoice uses the ISO code prefix — unambiguous and always renders). Minor units show only
// when non-zero (Nigerian subscription prices are whole naira today).
func fmtMoney(m money.Money) string {
	minor := m.Amount()
	neg := minor < 0
	if neg {
		minor = -minor
	}
	major := minor / 100
	kobo := minor % 100
	s := groupThousands(major)
	if kobo != 0 {
		s += "." + twoDigits(kobo)
	}
	sym := string(m.Currency()) + " "
	if neg {
		return "-" + sym + s
	}
	return sym + s
}

func groupThousands(n int64) string {
	in := strconv.FormatInt(n, 10)
	if len(in) <= 3 {
		return in
	}
	var out []byte
	pre := len(in) % 3
	if pre > 0 {
		out = append(out, in[:pre]...)
	}
	for i := pre; i < len(in); i += 3 {
		if len(out) > 0 {
			out = append(out, ',')
		}
		out = append(out, in[i:i+3]...)
	}
	return string(out)
}

func twoDigits(n int64) string {
	if n < 10 {
		return "0" + strconv.FormatInt(n, 10)
	}
	return strconv.FormatInt(n, 10)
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
	// The grace window (sprint 016): a pending_setup subscription whose consumer-chosen trial_ends_at is
	// still in the future is entitled to the top-tier plan (identity's "14-day trial" is expressed this
	// way now — a pending_setup sub with a trial_ends_at — not by a 'trialing' module status). Once the
	// card lands the sub flips to active and uses its own plan; if the window lapses before that, it
	// falls back to its own plan too.
	graceActive := sub.Status == StatusPendingSetup && sub.TrialEndsAt != nil && s.now().Before(*sub.TrialEndsAt)
	if graceActive {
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
// EnsureTrialing is identity's onboarding hook (kept name + signature for the composition root). It is
// a thin CONSUMER of the general module: a new business with no platform_plan subscription gets one in
// pending_setup with a 14-day trial_ends_at grace window (identity's "trial" is just this choice of
// ChargeNow=0 until the window ends — the module itself has no trial concept, sprint 016). Idempotent.
func (s *service) EnsureTrialing(ctx context.Context, businessID uuid.UUID) error {
	if _, found, err := s.repo.GetForBusinessPurpose(ctx, businessID, PurposePlatformPlan); err != nil {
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
	trialEnds := s.now().AddDate(0, trialMonths, 0) // sprint 021: 1-month trial (was 14 days)
	_, err = s.repo.CreateSubscription(ctx, db.CreateSubscriptionParams{
		BusinessID: businessID, PlanID: plan.ID, Cycle: CycleMonthly, Status: StatusPendingSetup,
		Provider: "mock", Purpose: PurposePlatformPlan, TrialEndsAt: &trialEnds,
		CurrentPeriodEnd: &trialEnds, RemainderMinor: 0,
	})
	return err
}

// HasPlatformPlan reports whether the business has a platform-plan subscription row (any status): the
// onboarding gate's server-side proof that checkout really happened (F-037).
func (s *service) HasPlatformPlan(ctx context.Context, businessID uuid.UUID) (bool, error) {
	_, found, err := s.repo.GetForBusinessPurpose(ctx, businessID, PurposePlatformPlan)
	return found, err
}

// StartOnboardingTrial is the sprint 021 F7 onboarding checkout: create the platform-plan subscription on
// the CHOSEN plan with the 1-month card-up-front trial (trial_ends_at = now + 1 month, no charge now),
// open a provider card-setup checkout (ChargeNow = 0), and return the hosted add-card URL. The sub stays
// pending_setup with the trial grace window until the card lands (synchronously for the mock, via webhook
// for Bachs); the first real charge is at trial_ends_at. Idempotent-ish: a business that already has a
// platform_plan sub is left as-is and its hosted URL is empty (nothing to add).
func (s *service) StartOnboardingTrial(ctx context.Context, businessID uuid.UUID, planCode, cycle, email string) (string, error) {
	// Idempotency guard (BUG-06): only a USABLE existing platform-plan sub blocks a second one. An orphan
	// pending_setup with NO card (a prior attempt where CreateCardSetup failed AFTER the row was created)
	// must NOT strand the business — reuse that row and open a fresh card session on it instead of
	// returning an empty URL forever. A cancelled sub never blocks.
	if existing, found, err := s.repo.GetForBusinessPurpose(ctx, businessID, PurposePlatformPlan); err != nil {
		return "", err
	} else if found && existing.Status != StatusCancelled {
		orphan := existing.Status == StatusPendingSetup && existing.CardCustomerRef == nil && existing.CardAuthRef == nil
		if !orphan {
			return "", nil // a real, usable platform-plan sub already exists — don't create a second
		}
		// Reuse the orphan: re-open a card session on it (validate inputs first, below).
		if !validCycle(cycle) {
			return "", ErrInvalidCycle
		}
		plan, ok, perr := s.repo.GetPlanByCode(ctx, strings.TrimSpace(planCode))
		if perr != nil {
			return "", perr
		}
		if !ok {
			return "", ErrUnknownPlan
		}
		if priceForCycle(plan, cycle).Amount() <= 0 {
			return "", ErrCycleNotPriced
		}
		prov, perr := s.provider.Payment(ctx)
		if perr != nil {
			return "", perr
		}
		return s.openCardSetup(ctx, businessID, existing.ID, prov, email)
	}
	// Validate cycle + plan up front and return sentinel errors so the caller maps them to a 400
	// (BUG-04 fix). An invalid cycle is a client error, not a silent coerce-to-monthly.
	if !validCycle(cycle) {
		return "", ErrInvalidCycle
	}
	plan, found, err := s.repo.GetPlanByCode(ctx, strings.TrimSpace(planCode))
	if err != nil {
		return "", err
	}
	if !found {
		return "", ErrUnknownPlan
	}
	// The plan must be priced for this cycle (a plan may not offer every cycle).
	if priceForCycle(plan, cycle).Amount() <= 0 {
		return "", ErrCycleNotPriced
	}
	trialEnds := s.now().AddDate(0, trialMonths, 0)
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return "", err
	}
	created, err := s.repo.CreateSubscription(ctx, db.CreateSubscriptionParams{
		BusinessID: businessID, PlanID: plan.ID, Cycle: cycle, Status: StatusPendingSetup,
		Provider: prov.Name(), Purpose: PurposePlatformPlan, TrialEndsAt: &trialEnds,
		CurrentPeriodEnd: &trialEnds, RemainderMinor: 0,
	})
	if err != nil {
		return "", err
	}
	return s.openCardSetup(ctx, businessID, created.ID, prov, email)
}

// openCardSetup opens the hosted add-card session for a pending_setup platform-plan sub and stores any
// synchronously-returned card auth. Bachs has no zero-amount NGN card-save (min ₦100), so the trial takes
// a ₦100 VERIFY HOLD as ChargeNow; it is REFUNDED once the card lands (HandleCardSetupWebhook), leaving
// the owner net ₦0 with a card on file. The first real charge is at trial_ends_at. The `verifyHold`
// metadata flag tells the card-setup handler to refund (not book) this charge. Used by both the
// fresh-create and the orphan-reuse paths (BUG-06).
func (s *service) openCardSetup(ctx context.Context, businessID, subID uuid.UUID, prov providers.PaymentProvider, email string) (string, error) {
	setup, err := prov.CreateCardSetup(ctx, providers.CardSetupReq{
		Reference: subID.String(), Email: strings.TrimSpace(email),
		ChargeNow: money.New(onboardingVerifyHoldMinor, money.NGN),
		Metadata: map[string]string{
			"businessId": businessID.String(), "subscriptionId": subID.String(),
			"purpose": PurposePlatformPlan, "verifyHold": "true",
		},
	})
	if err != nil {
		// Surface a known, client-fixable provider error (an undeliverable billing email) as a sentinel so
		// the onboarding caller returns a clean 422 on the email field, not a 500 (BUG-05).
		if providers.ProviderErrorCode(err) == "EMAIL_NOT_DELIVERABLE" {
			return "", ErrBillingEmailUndeliverable
		}
		return "", errors.New("card setup: " + err.Error())
	}
	// Park the hosted checkout id (chk_...) so the card-setup webhook can look the charge up and refund the
	// ₦100 verify hold (BUG-06b: the payment_method.saved event carries only cust_/pm_, NOT the ch_ refund
	// key — the refund key is resolved via VerifyCharge(chk_) → charge.payment_id).
	if setup.Reference != "" {
		_ = s.repo.SetPendingCharge(ctx, subID, setup.Reference)
	}
	// A synchronous provider (mock) returns an AuthRef now → store the card-on-file so the trial sub has a
	// card for the first charge at trial_ends_at. It stays pending_setup (the grace window is the trial).
	if setup.AuthRef != "" {
		if _, err := s.repo.SetCardAuth(ctx, businessID, subID, setup.AuthRef, setup.CustomerRef, prov.Name()); err != nil {
			return "", err
		}
	} else if setup.CustomerRef != "" {
		if _, err := s.repo.SetCardAuth(ctx, businessID, subID, "", setup.CustomerRef, prov.Name()); err != nil {
			return "", err
		}
	}
	return setup.HostedURL, nil
}

// ownerStartRequest builds the Start request for the owner-facing route from SERVER-SIDE truth: the total is
// the plan's price for the cycle and the first charge is the full price. Nothing money-shaped comes from
// the client (F-029: the route used to accept totalAmount/chargeNow from the request body, so a business
// could buy the top plan for a token amount).
func ownerStartRequest(plan db.Plan, cycle, email, reference string) StartSubscriptionReq {
	price := priceForCycle(plan, cycle)
	return StartSubscriptionReq{
		Purpose: PurposePlatformPlan, PlanCode: plan.Code, Cycle: cycle,
		ChargeNow: price, TotalAmount: price, Email: email, Reference: reference,
	}
}

// StartForOwner is the owner-facing "start my plan" entry: it accepts a plan + cycle only, and prices the
// subscription from the plans table. Only the platform plan can be started this way; other purposes are
// started by server-side modules through Start, never by a client-supplied amount.
func (s *service) StartForOwner(ctx context.Context, businessID uuid.UUID, req OwnerStartReq) httpx.ServiceResult[StartSubscriptionResult] {
	if p := strings.TrimSpace(req.Purpose); p != "" && p != PurposePlatformPlan {
		return failFields[StartSubscriptionResult](CodeValidation, map[string]string{"purpose": "not allowed"})
	}
	if !validCycle(req.Cycle) {
		return failFields[StartSubscriptionResult](CodeValidation, map[string]string{"cycle": "invalid"})
	}
	plan, found, err := s.repo.GetPlanByCode(ctx, strings.TrimSpace(req.PlanCode))
	if err != nil {
		return persist[StartSubscriptionResult]("load plan", err)
	}
	if !found {
		return failFields[StartSubscriptionResult](CodeValidation, map[string]string{"planCode": "unknown plan"})
	}
	if priceForCycle(plan, req.Cycle).Amount() <= 0 {
		return failFields[StartSubscriptionResult](CodeValidation, map[string]string{"cycle": "not priced for this plan"})
	}
	return s.Start(ctx, businessID, ownerStartRequest(plan, req.Cycle, req.Email, req.Reference))
}

// Start begins a subscription for ANY purpose (sprint 016). It creates the row in pending_setup, opens a
// provider card-setup checkout charging ChargeNow (for real), and returns where to send the payer. The
// subscription flips to active when the card + ChargeNow land — synchronously for a provider that
// tokenizes + charges inline (the mock), or via the payment_method.saved webhook (Bachs). The module has
// NO trial concept: ChargeNow==TotalAmount is an ordinary paid subscription; ChargeNow<TotalAmount leaves
// a remainder collected at the next cycle. Reference correlates the provider webhook back to this row.
func (s *service) Start(ctx context.Context, businessID uuid.UUID, req StartSubscriptionReq) httpx.ServiceResult[StartSubscriptionResult] {
	purpose := strings.TrimSpace(req.Purpose)
	if purpose == "" {
		purpose = PurposePlatformPlan
	}
	if !validCycle(req.Cycle) {
		return failFields[StartSubscriptionResult](CodeValidation, map[string]string{"cycle": "invalid"})
	}
	if req.ChargeNow.Amount() < 0 || req.TotalAmount.Amount() <= 0 {
		return failFields[StartSubscriptionResult](CodeValidation, map[string]string{"amount": "invalid"})
	}
	if req.ChargeNow.Amount() > req.TotalAmount.Amount() {
		// a consumer bug — never silently accept a ChargeNow that exceeds the full price.
		return failFields[StartSubscriptionResult](CodeValidation, map[string]string{"chargeNow": "exceeds totalAmount"})
	}
	plan, found, err := s.repo.GetPlanByCode(ctx, strings.TrimSpace(req.PlanCode))
	if err != nil {
		return persist[StartSubscriptionResult]("load plan", err)
	}
	if !found {
		return failFields[StartSubscriptionResult](CodeValidation, map[string]string{"planCode": "unknown"})
	}
	// one subscription per (business, purpose): if one already exists, this is a no-op conflict the
	// caller handles (e.g. identity's hook uses EnsureTrialing, not Start, for the idempotent case).
	if _, exists, err := s.repo.GetForBusinessPurpose(ctx, businessID, purpose); err != nil {
		return persist[StartSubscriptionResult]("check existing", err)
	} else if exists {
		return fail[StartSubscriptionResult](CodeAlreadyOnPlan)
	}

	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return httpx.Err[StartSubscriptionResult](httpx.NewFailure(CodeProviderDown).WithDiagnostic("select provider: " + err.Error()))
	}
	remainder := req.TotalAmount.Amount() - req.ChargeNow.Amount()

	// create the pending_setup row first, so its id is the reference the provider echoes back.
	created, err := s.repo.CreateSubscription(ctx, db.CreateSubscriptionParams{
		BusinessID: businessID, PlanID: plan.ID, Cycle: req.Cycle, Status: StatusPendingSetup,
		Provider: prov.Name(), Purpose: purpose, RemainderMinor: remainder,
	})
	if err != nil {
		return persist[StartSubscriptionResult]("create subscription", err)
	}
	ref := created.ID.String()

	setup, err := prov.CreateCardSetup(ctx, providers.CardSetupReq{
		Reference: ref, Email: strings.TrimSpace(req.Email), ChargeNow: req.ChargeNow,
		Metadata: map[string]string{"businessId": businessID.String(), "subscriptionId": ref, "purpose": purpose},
	})
	if err != nil {
		if f := cardSetupFailure[StartSubscriptionResult](err); f != nil {
			return *f
		}
		return httpx.Err[StartSubscriptionResult](httpx.NewFailure(CodeProviderDown).WithDiagnostic("card setup: " + err.Error()))
	}

	status := StatusPendingSetup
	// A provider that tokenizes + charges synchronously (the mock) reports "charged" + an AuthRef now —
	// activate immediately. Bachs reports "pending" with no AuthRef (the pm_... arrives via webhook), so
	// the row stays pending_setup until payment_method.saved fires.
	if setup.ChargeStatus == "charged" && setup.AuthRef != "" {
		if err := s.activateFromSetup(ctx, created, setup, req.ChargeNow, remainder); err != nil {
			return persist[StartSubscriptionResult]("activate", err)
		}
		status = StatusActive
	} else if setup.CustomerRef != "" {
		// stash the synchronously-known customer id now (Bachs) so the webhook only needs to add the pm_...
		if _, err := s.repo.SetCardAuth(ctx, businessID, created.ID, "", setup.CustomerRef, prov.Name()); err != nil {
			return persist[StartSubscriptionResult]("stash customer ref", err)
		}
	}
	return httpx.Ok(StartSubscriptionResult{
		SubscriptionID: ref, HostedURL: setup.HostedURL, Status: status,
	}, CodeCardAuthSet)
}

// activateFromSetup flips a just-created pending_setup subscription to active after a synchronous
// ChargeNow (mock path), posting the setup charge to the wallet and writing the setup invoice in one tx.
func (s *service) activateFromSetup(ctx context.Context, sub db.Subscription, setup providers.CardSetupResult, chargeNow money.Money, remainder int64) error {
	plan, _, _ := s.repo.GetPlan(ctx, sub.PlanID)
	end := periodEnd(s.now(), sub.Cycle)
	return s.repo.Tx(ctx, func(tr TxRepository) error {
		if _, ok, err := tr.Activate(ctx, sub.ID, setup.AuthRef, setup.CustomerRef, remainder, end); err != nil {
			return err
		} else if !ok {
			return nil // already activated (idempotent)
		}
		if chargeNow.Amount() > 0 {
			if err := s.postSubscriptionCharge(ctx, tr, sub, plan, chargeNow, ChargeKindSetup, s.now(), end); err != nil {
				return err
			}
		}
		return nil
	})
}

// HandleCardSetupWebhook activates a pending_setup subscription when its card-setup completes at the
// provider (Bachs payment_method.saved). RESOLUTION (sprint 016, corrected against the REAL event):
// the real Bachs payment_method.saved carries NO reference/metadata — only data.payment_method_id (the
// pm_, on ev.ProviderID) and data.customer.customer_id (the cust_, on ev.ChargeID). So we resolve the
// subscription by the CUSTOMER id we stored at Start (card_customer_ref), falling back to ev.Reference
// if a provider ever does send one. The pm_ becomes the card auth. Idempotent: a duplicate delivery
// finds the row already active and does nothing. Verified-signature events only (the controller checks).
func (s *service) HandleCardSetupWebhook(ctx context.Context, ev providers.WebhookEvent) error {
	var sub db.Subscription
	var found bool
	var err error
	// Primary: resolve by the customer id the event carries (ev.ChargeID for a card-setup event).
	if custID := strings.TrimSpace(ev.ChargeID); custID != "" {
		sub, found, err = s.repo.GetByCustomerRef(ctx, custID)
		if err != nil {
			return err
		}
	}
	// Fallback: a reference, if the provider sent one (ours is a sub UUID).
	if !found {
		if subID, perr := uuid.Parse(strings.TrimSpace(ev.Reference)); perr == nil {
			sub, found, err = s.repo.GetSubscription(ctx, subID)
			if err != nil {
				return err
			}
		}
	}
	if !found || sub.Status != StatusPendingSetup {
		return nil // unknown or already activated — idempotent no-op
	}
	authRef := ev.ProviderID // the pm_... the handler receives on the card-setup event
	custRef := ""
	if sub.CardCustomerRef != nil {
		custRef = *sub.CardCustomerRef // stashed synchronously at Start
	}

	// Onboarding TRIAL path (sprint 021): the card-setup charge was a ₦100 VERIFY HOLD, not the first
	// payment. The sub must STAY in its trial grace window (pending_setup + trial_ends_at), the card is
	// saved for the first real charge at trial_ends_at, and the hold is REFUNDED so the owner is net ₦0.
	if sub.TrialEndsAt != nil && s.now().Before(*sub.TrialEndsAt) {
		if _, err := s.repo.SetCardAuth(ctx, sub.BusinessID, sub.ID, authRef, custRef, sub.Provider); err != nil {
			return err
		}
		// Refund the ₦100 verify hold so the trial is net ₦0. The payment_method.saved event carries only
		// cust_/pm_ (NOT the ch_ refund key), so resolve the real charge id from the parked checkout id
		// (chk_, stored at openCardSetup) via VerifyCharge → charge.payment_id. Best-effort + idempotent
		// (a stable per-sub reference); a refund failure must never strand the saved card.
		if prov, perr := s.provider.Payment(ctx); perr == nil && sub.PendingChargeRef != nil {
			chk := strings.TrimSpace(*sub.PendingChargeRef)
			chargeID := strings.TrimSpace(ev.ChargeID) // some providers do carry the ch_ directly
			if chk != "" && (chargeID == "" || !strings.HasPrefix(chargeID, "ch_")) {
				if cr, verr := prov.VerifyCharge(ctx, chk); verr == nil && strings.HasPrefix(cr.ChargeID, "ch_") {
					chargeID = cr.ChargeID
				}
			}
			if strings.HasPrefix(chargeID, "ch_") {
				if _, rerr := prov.Refund(ctx, providers.RefundReq{
					ProviderRef: chargeID,
					Amount:      money.New(onboardingVerifyHoldMinor, money.NGN),
					Reference:   "verifyhold-refund:" + sub.ID.String(),
				}); rerr != nil {
					s.log.Warn("onboarding verify-hold refund failed (card still saved)", "subscription", sub.ID, "charge", chargeID, "err", rerr.Error())
				} else {
					_ = s.repo.SetPendingCharge(ctx, sub.ID, "") // refunded — clear the parked checkout id
				}
			}
		}
		return nil // trial stays pending_setup; first real charge is at trial_ends_at
	}

	plan, _, _ := s.repo.GetPlan(ctx, sub.PlanID)
	// The setup charge already happened at the provider (the hosted checkout); here we record it in the
	// books + activate. ChargeNow = what the hosted checkout collected. The event carries it when
	// present; otherwise it's (plan price for the cycle) - remainder, the platform_plan case.
	full := priceForCycle(plan, sub.Cycle)
	charge := money.New(full.Amount()-sub.RemainderMinor, full.Currency())
	if !ev.Amount.IsZero() {
		charge = ev.Amount
	}
	end := periodEnd(s.now(), sub.Cycle)
	return s.repo.Tx(ctx, func(tr TxRepository) error {
		if _, ok, err := tr.Activate(ctx, sub.ID, authRef, custRef, sub.RemainderMinor, end); err != nil {
			return err
		} else if !ok {
			return nil
		}
		if charge.Amount() > 0 {
			if err := s.postSubscriptionCharge(ctx, tr, sub, plan, charge, ChargeKindSetup, s.now(), end); err != nil {
				return err
			}
		}
		bid := sub.BusinessID
		return tr.Enqueue(ctx, EventSubRenewed, &bid, nil, subEventPayload{
			SubscriptionID: sub.ID.String(), Status: StatusActive, PlanCode: plan.Code,
			CurrentPeriodEnd: iso(end),
		})
	})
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
	// The amount to charge THIS cycle: the full period price, PLUS any remainder still owed from a
	// ChargeNow < TotalAmount setup (collected on the first cycle, then zeroed). Sprint 016.
	price := priceForCycle(plan, sub.Cycle)
	chargeAmt := price
	if sub.RemainderMinor > 0 {
		chargeAmt = money.New(price.Amount()+sub.RemainderMinor, price.Currency())
	}
	periodStart := s.now()
	if sub.CurrentPeriodEnd != nil {
		periodStart = *sub.CurrentPeriodEnd
	}
	newEnd := periodEnd(periodStart, sub.Cycle)

	// No card yet (grace window ending without a card attached) → straight to past_due, no charge attempt.
	if sub.CardAuthRef == nil || *sub.CardAuthRef == "" {
		return s.markChargeFailed(ctx, sub, plan, chargeAmt, periodStart, newEnd, "no card on file")
	}

	// Charge the provider the subscription's CARD was set up on (sprint 016 pinning fix) — never the
	// globally active provider. If that provider is no longer registered (its key was pulled), fail this
	// renewal cleanly into dunning, not a crash or a wrong-provider charge.
	prov, err := s.provider.PaymentNamed(ctx, sub.Provider)
	if err != nil {
		return s.markChargeFailed(ctx, sub, plan, chargeAmt, periodStart, newEnd, "provider unavailable: "+err.Error())
	}
	custRef := ""
	if sub.CardCustomerRef != nil {
		custRef = *sub.CardCustomerRef
	}
	// Two DIFFERENT keys, deliberately (sprint 016, found live):
	//   periodKey — STABLE per (subscription, period). It's the WALLET idempotency key, so the money can
	//     never double-post for one period no matter how many times a renewal is attempted.
	//   providerRef — UNIQUE per ATTEMPT. Bachs enforces reference uniqueness per org FOREVER, so a
	//     retry (a transient failure, or a same-day re-tick) with a period-stable ref hits
	//     DUPLICATE_REFERENCE (a real 400 that falsely dunned the renewal). A nonce makes each attempt's
	//     provider reference unique while the wallet key stays period-stable.
	periodKey := "sub-" + sub.ID.String() + "-" + periodStart.UTC().Format("20060102")

	// In-flight re-verify (sprint 016 hardening): if a PRIOR tick already created a charge that was
	// still settling, do NOT create a new one — verify that same charge. This closes the window where a
	// charge takes longer than the in-call poll to settle: a slow charge is confirmed on a later tick
	// instead of double-billed. A charge is CREATED only when there is no in-flight one.
	inFlight := ""
	if sub.PendingChargeRef != nil {
		inFlight = *sub.PendingChargeRef
	}

	var verifyRef string
	if inFlight != "" {
		verifyRef = inFlight // re-verify the parked charge; never re-charge
	} else {
		providerRef := periodKey + "-" + strconv.FormatInt(s.now().UnixNano(), 36)
		res, err := prov.ChargeAuthorization(ctx, providers.AuthChargeReq{
			Reference: providerRef, AuthRef: *sub.CardAuthRef, CustomerRef: custRef, Amount: chargeAmt,
		})
		if err != nil || res.Status == "failed" {
			reason := "charge failed"
			if err != nil {
				reason = err.Error()
			}
			return s.markChargeFailed(ctx, sub, plan, chargeAmt, periodStart, newEnd, reason)
		}
		if res.Status == "successful" {
			// settled synchronously — finalize below without a verify.
			return s.finalizeRenewal(ctx, sub, plan, chargeAmt, periodKey, periodStart, newEnd)
		}
		verifyRef = refOrProviderRef(providerRef, res.ProviderRef)
	}

	// Poll-first, bounded: a Bachs off-session charge settles asynchronously (~1s in sandbox), returning
	// "open" at create time. Re-verify the SAME charge id a few times with a short delay — never create a
	// new charge. If it still isn't successful after the short window, PARK the charge id and DEFER: the
	// next tick re-verifies the SAME charge (no new charge, no double-bill). A terminal failure dunns and
	// clears the parked ref.
	confirmed := false
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(1500 * time.Millisecond):
			}
		}
		verified, verr := prov.VerifyCharge(ctx, verifyRef)
		if verr == nil && verified.Status == "successful" {
			confirmed = true
			break
		}
		if verr == nil && verified.Status == "failed" {
			_ = s.repo.SetPendingCharge(ctx, sub.ID, "") // clear the parked ref before dunning
			return s.markChargeFailed(ctx, sub, plan, chargeAmt, periodStart, newEnd, "charge declined")
		}
	}
	if !confirmed {
		// park the in-flight charge id so the next tick re-verifies it instead of re-charging.
		if err := s.repo.SetPendingCharge(ctx, sub.ID, verifyRef); err != nil {
			return err
		}
		logging.FromContext(ctx, s.log).Info("renewal charge not yet confirmed — parked, deferring to next tick",
			"subscription", sub.ID.String(), "chargeRef", verifyRef)
		return nil // leave it due; the next tick re-verifies the parked charge. Not a failure.
	}

	return s.finalizeRenewal(ctx, sub, plan, chargeAmt, periodKey, periodStart, newEnd)
}

// finalizeRenewal advances the period, writes the paid period invoice, posts the subscription charge to
// the wallet, clears any parked in-flight charge + first-cycle remainder, and emits events — all in one
// tx, idempotent on the period key (sprint 016). Factored out so both the synchronous-success and the
// verify-confirmed paths finalize identically.
func (s *service) finalizeRenewal(ctx context.Context, sub db.Subscription, plan db.Plan, chargeAmt money.Money, periodKey string, periodStart, newEnd time.Time) error {

	// success: advance + paid invoice + ledger post, idempotent on the period ref. chargeAmt includes any
	// first-cycle remainder; the invoice is tagged 'period' for billing history (sprint 016).
	return s.repo.Tx(ctx, func(tr TxRepository) error {
		renewed, err := tr.Renew(ctx, sub.ID, newEnd)
		if err != nil {
			return err
		}
		// Clear any parked in-flight charge ref — this charge is now finalized (sprint 016 hardening).
		if sub.PendingChargeRef != nil {
			if err := tr.ClearPendingCharge(ctx, sub.ID); err != nil {
				return err
			}
		}
		// Collect-the-remainder is a one-time event on the first cycle after setup: once this renewal
		// (which charged price + remainder) commits, the remainder is paid off — zero it so later cycles
		// charge only the period price.
		if sub.RemainderMinor > 0 {
			if err := tr.ZeroRemainder(ctx, sub.ID); err != nil {
				return err
			}
		}
		kind := ChargeKindPeriod
		inv, err := tr.CreateInvoice(ctx, db.CreateInvoiceParams{
			SubscriptionID: sub.ID, BusinessID: sub.BusinessID, AmountMinor: chargeAmt.Amount(),
			Currency: string(chargeAmt.Currency()), PeriodStart: periodStart, PeriodEnd: newEnd, Status: "paid",
			PlanCode: &plan.Code, PlanName: &plan.Name, Cycle: &sub.Cycle, ChargeKind: &kind, // #13 snapshot + sprint 016 kind
		})
		if err != nil {
			return err
		}
		// The subscription fee is charged to the owner's CARD (external), not taken from the restaurant's
		// withdrawable sales balance (sprint 015 §7b — this fixes a real bug where the old post debited the
		// business `available`, quietly shrinking payout funds). It moves external → Servd's
		// subscription_revenue, touching NO business wallet. Platform-scoped post: BusinessID stays set so
		// the journal is still attributable to the tenant for scoped reads, but both wallet lines are
		// Servd's/external.
		if _, err := wallet.Post(ctx, tr.Tx(), wallet.Spec{
			BusinessID: sub.BusinessID, Kind: wallet.JKindSubscriptionCharge,
			IdempotencyKey: "sub:" + periodKey, Memo: "subscription " + plan.Code + " " + sub.Cycle,
			Lines: []wallet.Entry{
				wallet.Debit(wallet.Platform(), wallet.KindExternal, chargeAmt),
				wallet.Credit(wallet.Platform(), wallet.KindSubscriptionRevenue, chargeAmt),
			},
		}); err != nil {
			return err
		}
		bid := sub.BusinessID
		if err := tr.Enqueue(ctx, EventInvoicePaid, &bid, nil, invoiceEventPayload{
			InvoiceID: inv.ID.String(), SubscriptionID: sub.ID.String(), Status: "paid",
			AmountMinor: chargeAmt.Amount(), Currency: string(chargeAmt.Currency()),
		}); err != nil {
			return err
		}
		return tr.Enqueue(ctx, EventSubRenewed, &bid, nil, subEventPayload{
			SubscriptionID: sub.ID.String(), Status: renewed.Status, PlanCode: plan.Code,
			CurrentPeriodEnd: iso(newEnd),
		})
	})
}

// postSubscriptionCharge writes one subscription-charge invoice (tagged with its kind) + the matching
// wallet journal (external → subscription_revenue), inside the caller's tx (sprint 016). Shared by the
// setup charge (Start / card-setup webhook) and could back renewal too; renewOne keeps its own inline
// post for now (identical shape). Idempotent on the journal key the caller embeds in chargeKind+period.
func (s *service) postSubscriptionCharge(ctx context.Context, tr TxRepository, sub db.Subscription, plan db.Plan, amt money.Money, chargeKind string, periodStart, periodEndAt time.Time) error {
	kind := chargeKind
	inv, err := tr.CreateInvoice(ctx, db.CreateInvoiceParams{
		SubscriptionID: sub.ID, BusinessID: sub.BusinessID, AmountMinor: amt.Amount(),
		Currency: string(amt.Currency()), PeriodStart: periodStart, PeriodEnd: periodEndAt, Status: "paid",
		PlanCode: &plan.Code, PlanName: &plan.Name, Cycle: &sub.Cycle, ChargeKind: &kind,
	})
	if err != nil {
		return err
	}
	if _, err := wallet.Post(ctx, tr.Tx(), wallet.Spec{
		BusinessID: sub.BusinessID, Kind: wallet.JKindSubscriptionCharge,
		IdempotencyKey: "sub:" + chargeKind + ":" + sub.ID.String() + ":" + periodStart.UTC().Format("20060102150405"),
		Memo:           "subscription " + chargeKind + " " + plan.Code + " " + sub.Cycle,
		Lines: []wallet.Entry{
			wallet.Debit(wallet.Platform(), wallet.KindExternal, amt),
			wallet.Credit(wallet.Platform(), wallet.KindSubscriptionRevenue, amt),
		},
	}); err != nil {
		return err
	}
	bid := sub.BusinessID
	return tr.Enqueue(ctx, EventInvoicePaid, &bid, nil, invoiceEventPayload{
		InvoiceID: inv.ID.String(), SubscriptionID: sub.ID.String(), Status: "paid",
		AmountMinor: amt.Amount(), Currency: string(amt.Currency()),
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

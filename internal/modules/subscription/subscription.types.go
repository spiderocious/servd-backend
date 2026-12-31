package subscription

import (
	"encoding/json"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"
)

// Billing cycles (RFC §3f.iii) and subscription states (RFC §3g.v).
const (
	CycleMonthly   = "monthly"
	CycleQuarterly = "quarterly"
	CycleAnnual    = "annual"

	// Status model (sprint 016). 'trialing' is GONE as a module-assigned status — the module has no
	// trial concept; a "trial" is a consumer's choice of ChargeNow < TotalAmount. A subscription is:
	//   pending_setup — created, hosted checkout open, card + ChargeNow not yet landed (no entitlement
	//                   unless a trial_ends_at grace window is set — see entitlement logic);
	//   active        — card established + ChargeNow collected (regardless of whether ChargeNow was the
	//                   full TotalAmount or a fraction — the module doesn't distinguish);
	//   past_due      — a charge (setup or renewal) failed; dunning applies;
	//   paused/cancelled — unchanged.
	StatusPendingSetup = "pending_setup"
	StatusActive       = "active"
	StatusPastDue      = "past_due"
	StatusPaused       = "paused"
	StatusCancelled    = "cancelled"
)

// Purposes (sprint 016) — what a subscription is FOR. A free, namespaced string; a new consumer adds a
// constant here (or in its own module) with no migration.
const (
	PurposePlatformPlan = "platform_plan"
)

// Subscription-charge kinds recorded on an invoice (sprint 016 billing history). The money still flows
// through one wallet journal; this is the per-attempt audit label.
const (
	ChargeKindSetup  = "setup"
	ChargeKindPeriod = "period"
	ChargeKindRetry  = "retry"
)

// trialMonths is the card-required free trial length. Sprint 021 (D-trial): changed from 14 days to
// 1 MONTH, card up front, first charge at trial_ends_at. maxPauseMonths caps a pause (up to 3 months).
const (
	trialMonths                  = 1
	maxPauseMonths               = 3
	maxFailedChargesBeforeCancel = 4 // dunning: after this many failed renewals, cancel
	// onboardingVerifyHoldMinor is the amount charged during the onboarding card-setup checkout so a card
	// can be saved. Bachs has no zero-amount NGN card-save (min ₦100), so the trial takes a ₦100 verify
	// hold and REFUNDS it once the card lands — the owner is left net ₦0 with a card on file for the first
	// real charge at trial_ends_at (sprint 021 BUG-CRIT-01 fix).
	onboardingVerifyHoldMinor int64 = 10000 // ₦100.00 in kobo
)

// --- wire requests ---

// ChangePlanReq switches plan and/or cycle. Takes effect immediately (proration is a later pass;
// today the new price applies from the next period).
type ChangePlanReq struct {
	PlanCode string `json:"planCode"`
	Cycle    string `json:"cycle"`
}

// SetBillingContactReq sets the billing contact email (#12). A blank/omitted email clears it (billing
// then falls back to the owner's account email).
type SetBillingContactReq struct {
	Email string `json:"email"`
}

// SetCardReq saves the card-authorization reference the renewal scheduler recurs on. The auth is
// obtained by the client via a provider tokenization flow (the hosted add-card page from
// InitiateCardSetup, FLAG-02); we only ever store the reference, never the PAN/CVV.
type SetCardReq struct {
	AuthRef     string `json:"authRef"`
	Provider    string `json:"provider"`
	CustomerRef string `json:"customerRef"` // provider customer id (Bachs cust_...); empty for one-slot providers (sprint 016)
}

// StartSubscriptionReq is the general "start a subscription for ANY purpose" input (sprint 016). The
// module charges ChargeNow immediately (for real) and remembers TotalAmount-ChargeNow as still owed,
// collected at the next cycle boundary. The module has NO trial concept — ChargeNow==TotalAmount is an
// ordinary paid subscription; ChargeNow<TotalAmount is the consumer's own notion of e.g. a trial fee.
type StartSubscriptionReq struct {
	Purpose     string      `json:"purpose"`     // e.g. "platform_plan"; free namespaced string
	PlanCode    string      `json:"planCode"`    // the plan this subscription is for (platform_plan today)
	Cycle       string      `json:"cycle"`       // monthly | quarterly | annual
	ChargeNow   money.Money  `json:"-"`           // debit now, for real (<= TotalAmount)
	TotalAmount money.Money  `json:"-"`           // full price; TotalAmount-ChargeNow is the remainder
	Email       string      `json:"email"`       // for the hosted checkout
	Reference   string      `json:"reference"`   // caller's correlation id
}

// OwnerStartReq is what the owner-facing route accepts: a plan and a cycle, never an amount (F-029).
type OwnerStartReq struct {
	Purpose   string `json:"purpose"`
	PlanCode  string `json:"planCode"`
	Cycle     string `json:"cycle"`
	Email     string `json:"email"`
	Reference string `json:"reference"`
}

// StartSubscriptionResult is what Start returns: the subscription id, where to send the payer to add a
// card (+ pay ChargeNow), and the status ("pending_setup" until the hosted page completes, "active"
// once ChargeNow landed synchronously — e.g. the mock).
type StartSubscriptionResult struct {
	SubscriptionID string `json:"subscriptionId"`
	HostedURL      string `json:"hostedUrl"`
	Status         string `json:"status"`
}

// CardSetupView is where to send the owner to add a card (FLAG-02). The frontend launches HostedURL;
// the raw card is entered on the provider's own page, so the PAN/CVV never touch the frontend or
// backend. The provider returns a reusable auth token (synchronously via AuthRef here, or later via a
// card-setup webhook) which is stored through POST /owner/billing/card for recurring renewal charges.
type CardSetupView struct {
	HostedURL string `json:"hostedUrl"`
	Reference string `json:"reference"`
	// AuthRef is populated only when the provider tokenizes synchronously (e.g. the mock in dev); for
	// real hosted flows it arrives later on the card-setup webhook and this is empty.
	AuthRef string `json:"authRef,omitempty"`
}

// PauseReq pauses an active subscription for a number of whole months (1..3).
type PauseReq struct {
	Months int `json:"months"`
}

// --- wire responses ---

// PlanView is one plan in the catalogue (RFC §3f.iv). prices/limits/features are decoded from the
// plan's jsonb so the frontend reads typed fields, not raw JSON.
type PlanView struct {
	ID       string                 `json:"id"`
	Code     string                 `json:"code"`
	Name     string                 `json:"name"`
	Currency string                 `json:"currency"`
	Prices   map[string]money.Money `json:"prices"` // cycle -> Money (FLAG-08: {amount,currency,currencyCode}, not a bare minor-unit int)
	Limits   map[string]int64       `json:"limits"` // -1 = unlimited
	Features map[string]bool        `json:"features"`
}

// BillingView is the owner's billing summary (RFC §3f.iii): the current plan + subscription state.
type BillingView struct {
	SubscriptionID    string      `json:"subscriptionId"`
	Status            string      `json:"status"`
	Cycle             string      `json:"cycle"`
	Plan              PlanView    `json:"plan"`
	Price             money.Money `json:"price"` // the price for the chosen cycle
	Provider          string      `json:"provider"`
	HasCard           bool        `json:"hasCard"`
	TrialEndsAt       *string     `json:"trialEndsAt"`
	CurrentPeriodEnd  *string     `json:"currentPeriodEnd"`
	PausedUntil       *string     `json:"pausedUntil"`
	CancelAtPeriodEnd bool        `json:"cancelAtPeriodEnd"`
	FailedCharges     int32       `json:"failedCharges"`
	BillingEmail      *string     `json:"billingEmail"` // #12: billing contact; null ⇒ invoices go to the owner's account email
}

// InvoiceView is one invoice (RFC §3f.v).
type InvoiceView struct {
	ID          string      `json:"id"`
	Amount      money.Money `json:"amount"`
	Status      string      `json:"status"`
	PeriodStart string      `json:"periodStart"`
	PeriodEnd   string      `json:"periodEnd"`
	PlanCode    *string     `json:"planCode"` // #13: plan snapshot at invoice time; null for pre-snapshot rows
	PlanName    *string     `json:"planName"`
	Cycle       *string     `json:"cycle"`
	PdfRef      *string     `json:"pdfRef"`
	CreatedAt   string      `json:"createdAt"`
}

// InvoicePdfView carries a short-lived presigned link to the rendered invoice PDF (invoice-PDF
// download endpoint). The client opens downloadUrl; filename is the suggested save-as name.
type InvoicePdfView struct {
	DownloadURL string `json:"downloadUrl"`
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
}

// --- mappers ---

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

// decodeJSONMap safely decodes a plan jsonb string into a typed map; a malformed value yields an
// empty map rather than a failure (plans are migration-seeded, so this is belt-and-braces).
func decodeInt64Map(s string) map[string]int64 {
	out := map[string]int64{}
	if s == "" {
		return out
	}
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

func decodeBoolMap(s string) map[string]bool {
	out := map[string]bool{}
	if s == "" {
		return out
	}
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

func toPlanView(p db.Plan) PlanView {
	return PlanView{
		ID:       p.ID.String(),
		Code:     p.Code,
		Name:     p.Name,
		Currency: p.Currency,
		Prices:   decodeMoneyMap(p.Prices, p.Currency),
		Limits:   decodeInt64Map(p.Limits),
		Features: decodeBoolMap(p.Features),
	}
}

// decodeMoneyMap decodes the plan's prices jsonb ({cycle -> minor units}) into a map of Money values
// in the plan's currency (FLAG-08). The stored shape stays a bare minor-unit map — only the wire
// shape is lifted to the standard {amount,currency,currencyCode} Money object every other price in
// the API uses, so a client can run plan prices through the same parseMoney() as everything else.
func decodeMoneyMap(s, currency string) map[string]money.Money {
	raw := decodeInt64Map(s)
	out := make(map[string]money.Money, len(raw))
	cur := money.Currency(currency)
	for cycle, minor := range raw {
		out[cycle] = money.New(minor, cur)
	}
	return out
}

// priceForCycle reads the plan's price for a cycle; 0 if the cycle isn't priced.
func priceForCycle(p db.Plan, cycle string) money.Money {
	return money.New(decodeInt64Map(p.Prices)[cycle], money.Currency(p.Currency))
}

func toBillingView(s db.Subscription, p db.Plan) BillingView {
	return BillingView{
		SubscriptionID:    s.ID.String(),
		Status:            s.Status,
		Cycle:             s.Cycle,
		Plan:              toPlanView(p),
		Price:             priceForCycle(p, s.Cycle),
		Provider:          s.Provider,
		HasCard:           s.CardAuthRef != nil && *s.CardAuthRef != "",
		TrialEndsAt:       isoPtr(s.TrialEndsAt),
		CurrentPeriodEnd:  isoPtr(s.CurrentPeriodEnd),
		PausedUntil:       isoPtr(s.PausedUntil),
		CancelAtPeriodEnd: s.CancelAtPeriodEnd,
		FailedCharges:     s.FailedCharges,
		BillingEmail:      s.BillingEmail, // #12
	}
}

func toInvoiceView(i db.Invoice) InvoiceView {
	return InvoiceView{
		ID:          i.ID.String(),
		Amount:      money.New(i.AmountMinor, money.Currency(i.Currency)),
		Status:      i.Status,
		PeriodStart: iso(i.PeriodStart),
		PeriodEnd:   iso(i.PeriodEnd),
		PlanCode:    i.PlanCode, // #13
		PlanName:    i.PlanName,
		Cycle:       i.Cycle,
		PdfRef:      i.PdfRef,
		CreatedAt:   iso(i.CreatedAt),
	}
}

// periodEnd advances a period start by the cycle length (RFC §6e.ii).
func periodEnd(from time.Time, cycle string) time.Time {
	switch cycle {
	case CycleQuarterly:
		return from.AddDate(0, 3, 0)
	case CycleAnnual:
		return from.AddDate(1, 0, 0)
	default:
		return from.AddDate(0, 1, 0)
	}
}

// validCycle reports whether a cycle string is one of the three allowed.
func validCycle(c string) bool {
	return c == CycleMonthly || c == CycleQuarterly || c == CycleAnnual
}

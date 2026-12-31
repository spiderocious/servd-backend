package subscription

import (
	"context"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Repository is the Postgres seam. The renewal path (charge → advance period → write invoice →
// ledger post → outbox) runs inside one Tx so a subscription is never advanced without its invoice
// and its money move.
type Repository interface {
	Tx(ctx context.Context, fn func(TxRepository) error) error

	ListActivePlans(ctx context.Context) ([]db.Plan, error)
	GetPlan(ctx context.Context, id uuid.UUID) (db.Plan, bool, error)
	GetPlanByCode(ctx context.Context, code string) (db.Plan, bool, error)

	GetForBusiness(ctx context.Context, businessID uuid.UUID) (db.Subscription, bool, error)
	// GetForBusinessPurpose resolves the subscription for a (business, purpose) — the multi-sub lookup
	// (sprint 016). GetForBusiness is the platform_plan shortcut.
	GetForBusinessPurpose(ctx context.Context, businessID uuid.UUID, purpose string) (db.Subscription, bool, error)
	GetSubscription(ctx context.Context, id uuid.UUID) (db.Subscription, bool, error)
	// GetByCustomerRef resolves a subscription by the provider customer id stored at card-setup
	// (sprint 016) — how the payment_method.saved webhook finds which subscription to activate, since
	// the real Bachs event carries only the customer_id.
	GetByCustomerRef(ctx context.Context, customerRef string) (db.Subscription, bool, error)
	CreateSubscription(ctx context.Context, p db.CreateSubscriptionParams) (db.Subscription, error)
	SetPlan(ctx context.Context, businessID, id, planID uuid.UUID, cycle string) (db.Subscription, error)
	// SetCardAuth stores the reusable card identifiers (authRef + optional customerRef) + provider.
	SetCardAuth(ctx context.Context, businessID, id uuid.UUID, authRef, customerRef, provider string) (db.Subscription, error)
	// Activate flips a pending_setup subscription to active once its card + ChargeNow have landed,
	// setting the card ids, the remainder still owed, and the first period end (sprint 016).
	Activate(ctx context.Context, id uuid.UUID, authRef, customerRef string, remainderMinor int64, periodEnd time.Time) (db.Subscription, bool, error)
	// SetRemainder sets/zeroes the remainder after the first cycle collects it (sprint 016).
	SetRemainder(ctx context.Context, id uuid.UUID, remainderMinor int64) (db.Subscription, error)
	// SetPendingCharge parks (ref != "") or clears (ref == "") the in-flight renewal charge id
	// (sprint 016 hardening). Non-tx: used when a charge is still settling after the in-call poll.
	SetPendingCharge(ctx context.Context, id uuid.UUID, chargeRef string) error
	Pause(ctx context.Context, businessID, id uuid.UUID, until *time.Time) (db.Subscription, bool, error)
	Resume(ctx context.Context, businessID, id uuid.UUID) (db.Subscription, bool, error)
	ScheduleCancel(ctx context.Context, businessID, id uuid.UUID) (db.Subscription, error)
	UpdateBillingEmail(ctx context.Context, businessID uuid.UUID, email *string) (db.Subscription, bool, error) // #12

	ListDue(ctx context.Context, now time.Time, limit int32) ([]db.Subscription, error)

	ListInvoices(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.Invoice, error)
	GetInvoice(ctx context.Context, businessID, id uuid.UUID) (db.Invoice, bool, error)
	// InvoiceBillTo resolves the business name + billing contact for an invoice's bill-to block.
	InvoiceBillTo(ctx context.Context, businessID, id uuid.UUID) (businessName string, billingEmail *string, err error)
	// SetInvoicePdfRef caches the rendered PDF's object-storage ref so a re-download re-presigns the
	// same object instead of re-rendering.
	SetInvoicePdfRef(ctx context.Context, businessID, id uuid.UUID, ref string) error
}

// StorageResolver resolves the active object store at call time (global selection; a runtime admin
// switch takes effect without a restart). Used to render→store→presign the invoice PDF. Mirrors the
// exportjob seam so the same registry impl backs both.
type StorageResolver interface {
	Storage(ctx context.Context) (providers.BlobStorage, error)
}

// TxRepository is the subset usable inside Tx; it exposes the live pgx.Tx so the ledger posts on the
// same transaction, plus the renewal state transitions and the outbox enqueue.
type TxRepository interface {
	Tx() pgx.Tx
	// Activate flips a pending_setup subscription to active inside the tx (sprint 016). ok=false when it
	// was no longer pending_setup (idempotent on a duplicate webhook).
	Activate(ctx context.Context, id uuid.UUID, authRef, customerRef string, remainderMinor int64, periodEnd time.Time) (db.Subscription, bool, error)
	Renew(ctx context.Context, id uuid.UUID, periodEnd time.Time) (db.Subscription, error)
	// ZeroRemainder clears a subscription's first-cycle remainder once it's collected (sprint 016).
	ZeroRemainder(ctx context.Context, id uuid.UUID) error
	// ClearPendingCharge clears the in-flight renewal charge id inside the finalize tx (sprint 016).
	ClearPendingCharge(ctx context.Context, id uuid.UUID) error
	MarkPastDue(ctx context.Context, id uuid.UUID) (db.Subscription, error)
	CancelNow(ctx context.Context, id uuid.UUID) (db.Subscription, error)
	CreateInvoice(ctx context.Context, p db.CreateInvoiceParams) (db.Invoice, error)
	SetInvoiceStatus(ctx context.Context, id uuid.UUID, status string, paymentID *uuid.UUID, pdfRef *string) (db.Invoice, error)
	Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error
}

// Provider gives the active PaymentProvider (global selection) so the renewal scheduler can
// ChargeAuthorization against the stored card (RFC §6e — Servd-owned recurring).
type Provider interface {
	Payment(ctx context.Context) (providers.PaymentProvider, error)
	// PaymentNamed resolves a SPECIFIC provider by name (sprint 016). renewOne uses it to charge the
	// provider the subscription's card was set up on, not the globally active one. Empty name ⇒ active.
	PaymentNamed(ctx context.Context, name string) (providers.PaymentProvider, error)
}

// Service is the seam other modules depend on — chiefly the FEATURE GATE (RFC §3f.iv: the plan
// gates features and limits). Enforce* return a ServiceResult the caller can short-circuit on.
type Service interface {
	// FeatureEnabled reports whether the business's plan includes a named feature (e.g. "ai_snap").
	FeatureEnabled(ctx context.Context, businessID uuid.UUID, feature string) (bool, error)
	// LimitFor returns the business's plan limit for a key (e.g. "staff"); -1 means unlimited.
	LimitFor(ctx context.Context, businessID uuid.UUID, key string) (int64, error)
	// EnsureTrialing creates a pending_setup subscription with a 14-day grace window on the Starter plan
	// for a new business, if it has none (idempotent). Called from signup at the composition root.
	EnsureTrialing(ctx context.Context, businessID uuid.UUID) error
	// RunDueRenewals is the worker's entry point: charge + advance every due subscription.
	RunDueRenewals(ctx context.Context, batch int32) (int, error)
	// Start begins a subscription for any purpose (sprint 016). See the service impl.
	Start(ctx context.Context, businessID uuid.UUID, req StartSubscriptionReq) httpx.ServiceResult[StartSubscriptionResult]
	// ListPlans is exposed on the cross-module seam for the sprint 021 onboarding checkout (the wizard
	// lists plans under the identity token).
	ListPlans(ctx context.Context) httpx.ServiceResult[[]PlanView]
	// StartOnboardingTrial creates the chosen-plan subscription with the 1-month card-up-front trial and
	// returns the hosted add-card URL (sprint 021 F7). The cross-module seam for the onboarding wizard.
	StartOnboardingTrial(ctx context.Context, businessID uuid.UUID, planCode, cycle, email string) (hostedURL string, err error)
	// HasPlatformPlan reports whether the business has a platform-plan subscription (onboarding gate, F-037).
	HasPlatformPlan(ctx context.Context, businessID uuid.UUID) (bool, error)
	// HandleCardSetupWebhook activates a pending_setup subscription on a provider card-setup completion
	// event (Bachs payment_method.saved). Verified-signature events only.
	HandleCardSetupWebhook(ctx context.Context, ev providers.WebhookEvent) error
}

// controllerService is the owner-facing surface the controllers call.
type controllerService interface {
	ListPlans(ctx context.Context) httpx.ServiceResult[[]PlanView]
	GetBilling(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BillingView]
	ChangePlan(ctx context.Context, businessID uuid.UUID, req ChangePlanReq) httpx.ServiceResult[BillingView]
	SetBillingContact(ctx context.Context, businessID uuid.UUID, req SetBillingContactReq) httpx.ServiceResult[BillingView] // #12
	SetCard(ctx context.Context, businessID uuid.UUID, req SetCardReq) httpx.ServiceResult[BillingView]
	InitiateCardSetup(ctx context.Context, businessID uuid.UUID, email string) httpx.ServiceResult[CardSetupView]
	StartForOwner(ctx context.Context, businessID uuid.UUID, req OwnerStartReq) httpx.ServiceResult[StartSubscriptionResult]
	Cancel(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BillingView]
	Pause(ctx context.Context, businessID uuid.UUID, req PauseReq) httpx.ServiceResult[BillingView]
	Resume(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BillingView]
	ListInvoices(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]InvoiceView]
	GetInvoice(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[InvoiceView]
	InvoicePDF(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[InvoicePdfView]
}

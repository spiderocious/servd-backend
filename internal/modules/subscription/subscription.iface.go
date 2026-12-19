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
	GetSubscription(ctx context.Context, id uuid.UUID) (db.Subscription, bool, error)
	CreateSubscription(ctx context.Context, p db.CreateSubscriptionParams) (db.Subscription, error)
	SetPlan(ctx context.Context, businessID, id, planID uuid.UUID, cycle string) (db.Subscription, error)
	SetCardAuth(ctx context.Context, businessID, id uuid.UUID, authRef, provider string) (db.Subscription, error)
	Pause(ctx context.Context, businessID, id uuid.UUID, until *time.Time) (db.Subscription, bool, error)
	Resume(ctx context.Context, businessID, id uuid.UUID) (db.Subscription, bool, error)
	ScheduleCancel(ctx context.Context, businessID, id uuid.UUID) (db.Subscription, error)
	UpdateBillingEmail(ctx context.Context, businessID uuid.UUID, email *string) (db.Subscription, bool, error) // #12

	ListDue(ctx context.Context, now time.Time, limit int32) ([]db.Subscription, error)

	ListInvoices(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.Invoice, error)
	GetInvoice(ctx context.Context, businessID, id uuid.UUID) (db.Invoice, bool, error)
}

// TxRepository is the subset usable inside Tx; it exposes the live pgx.Tx so the ledger posts on the
// same transaction, plus the renewal state transitions and the outbox enqueue.
type TxRepository interface {
	Tx() pgx.Tx
	Renew(ctx context.Context, id uuid.UUID, periodEnd time.Time) (db.Subscription, error)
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
}

// Service is the seam other modules depend on — chiefly the FEATURE GATE (RFC §3f.iv: the plan
// gates features and limits). Enforce* return a ServiceResult the caller can short-circuit on.
type Service interface {
	// FeatureEnabled reports whether the business's plan includes a named feature (e.g. "ai_snap").
	FeatureEnabled(ctx context.Context, businessID uuid.UUID, feature string) (bool, error)
	// LimitFor returns the business's plan limit for a key (e.g. "staff"); -1 means unlimited.
	LimitFor(ctx context.Context, businessID uuid.UUID, key string) (int64, error)
	// EnsureTrialing creates a 14-day trialing subscription on the Starter plan for a new business,
	// if it has none (idempotent). Called from signup at the composition root.
	EnsureTrialing(ctx context.Context, businessID uuid.UUID) error
	// RunDueRenewals is the worker's entry point: charge + advance every due subscription.
	RunDueRenewals(ctx context.Context, batch int32) (int, error)
}

// controllerService is the owner-facing surface the controllers call.
type controllerService interface {
	ListPlans(ctx context.Context) httpx.ServiceResult[[]PlanView]
	GetBilling(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BillingView]
	ChangePlan(ctx context.Context, businessID uuid.UUID, req ChangePlanReq) httpx.ServiceResult[BillingView]
	SetBillingContact(ctx context.Context, businessID uuid.UUID, req SetBillingContactReq) httpx.ServiceResult[BillingView] // #12
	SetCard(ctx context.Context, businessID uuid.UUID, req SetCardReq) httpx.ServiceResult[BillingView]
	InitiateCardSetup(ctx context.Context, businessID uuid.UUID, email string) httpx.ServiceResult[CardSetupView]
	Cancel(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BillingView]
	Pause(ctx context.Context, businessID uuid.UUID, req PauseReq) httpx.ServiceResult[BillingView]
	Resume(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BillingView]
	ListInvoices(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]InvoiceView]
	GetInvoice(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[InvoiceView]
}

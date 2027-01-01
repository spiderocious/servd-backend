package payment

import (
	"context"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// OrderInfo is the slice of an order the payment module needs: what to charge + where to fan the
// SSE + whether it's already settled. Adapted from the order module at the composition root.
type OrderInfo struct {
	ID           uuid.UUID
	BusinessID   uuid.UUID
	BranchID     uuid.UUID
	TotalMinor   int64
	Currency     string
	PaymentState string // unpaid | paid | refunded | partial
	Status       string // the order's lifecycle status; a voided order takes no money
}

// OrderLookup reads an order for payment. ok=false means no such order in this business.
type OrderLookup interface {
	Lookup(ctx context.Context, businessID, orderID uuid.UUID) (OrderInfo, bool, error)
}

// GuestOrderLookup resolves a guest's (tableToken, order ref) to the same OrderInfo, guarded to the
// token's business + table (FLAG-23). ok=false means a bad token or an order that isn't this table's.
// The composition root adapts order.Service.ResolveGuestOrder to this seam.
type GuestOrderLookup interface {
	ResolveGuestOrder(ctx context.Context, token, ref string) (OrderInfo, bool, error)
}

// RawCapture stores a provider's raw webhook payload before processing (RFC §6f.ii — captured to
// Mongo first, for audit + replay). Best-effort: a capture failure must not drop the webhook.
type RawCapture interface {
	Capture(ctx context.Context, provider string, raw []byte, headers map[string]string)
}

// Repository is the Postgres seam. Capture (the webhook/cash settle) runs the payment flip + ledger
// post + order payment-state flip + outbox event in ONE tx, so money and state never diverge.
type Repository interface {
	Tx(ctx context.Context, fn func(TxRepository) error) error

	CreatePayment(ctx context.Context, p db.CreatePaymentParams) (db.Payment, error)
	GetPayment(ctx context.Context, businessID, id uuid.UUID) (db.Payment, bool, error)
	GetPaymentByRef(ctx context.Context, ref string) (db.Payment, bool, error)
	GetPaymentByProviderRef(ctx context.Context, provider, providerRef string) (db.Payment, bool, error)
	SetProviderRef(ctx context.Context, id uuid.UUID, providerRef string, hostedURL *string) error
	// SetChargeRef stores the provider's refund-key charge id ("ch_...") captured on verify (sprint
	// 016). Separate from provider_ref (which keeps the checkout_id); no COALESCE.
	SetChargeRef(ctx context.Context, id uuid.UUID, chargeRef string) error
	ListForOrder(ctx context.Context, businessID, orderID uuid.UUID) ([]db.Payment, error)
	ListForBusiness(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.Payment, error)
	// GetByID resolves a payment by id alone (NOT tenant-scoped) — the reconcile/verify system path.
	GetByID(ctx context.Context, id uuid.UUID) (db.Payment, bool, error)
	// ListPendingToReconcile is the poll-first backstop: pending payments with a provider ref created
	// before the cutoff, oldest first.
	ListPendingToReconcile(ctx context.Context, olderThan time.Time, limit int32) ([]db.Payment, error)
}

// PollScheduler tracks the on-demand verify backoff schedule per payment ref (RFC poll-first). It is
// Redis-backed in prod and in-memory in tests. Arm starts/advances a ref's schedule with widening
// intervals; Due lists refs whose next poll time has arrived (and advances them); Clear drops a ref
// once it settles or its schedule expires. A ref whose schedule has expired is NOT returned by Due
// again until re-armed (the UX "back to I've paid" state).
type PollScheduler interface {
	Arm(ctx context.Context, ref string) error
	Due(ctx context.Context, limit int) ([]string, error)
	Clear(ctx context.Context, ref string) error
}

// TxRepository is the subset usable inside Tx — it also exposes the live pgx.Tx so the ledger engine
// (which posts on a tx) shares the same transaction, and lets the module set order payment-state and
// enqueue the SSE event atomically with the capture.
type TxRepository interface {
	Tx() pgx.Tx
	// LockOrderForSettle takes a FOR UPDATE row lock on the order and returns its current
	// payment_state, so the settle tx can re-check "already paid" UNDER the lock (BUG-01): two
	// concurrent cash settles of one order serialise here — the second blocks until the first
	// commits, then sees state 'paid' and is rejected instead of double-crediting. ok=false means
	// no such order in this business.
	LockOrderForSettle(ctx context.Context, businessID, orderID uuid.UUID) (paymentState string, ok bool, err error)
	// LockPaymentForUpdate row-locks a payment inside the refund tx (BUG-03) so the cumulative-refund
	// ceiling is enforced race-free. ok=false means no such payment in this business.
	LockPaymentForUpdate(ctx context.Context, businessID, paymentID uuid.UUID) (db.Payment, bool, error)
	// SumRefundedMinor totals the already-refunded minor units for a payment (sum of refund journals'
	// available-debit lines), read under the payment lock.
	SumRefundedMinor(ctx context.Context, paymentID uuid.UUID) (int64, error)
	CreatePayment(ctx context.Context, p db.CreatePaymentParams) (db.Payment, error)
	MarkSuccessful(ctx context.Context, id uuid.UUID, providerRef *string, feeMinor int64, auth *providers.PaymentAuthDetail) (db.Payment, bool, error) // auth: #18 method detail, nil when none reported
	// SetChargeRef captures the refund-key charge id inside the capture tx (sprint 016).
	SetChargeRef(ctx context.Context, id uuid.UUID, chargeRef string) error
	MarkFailed(ctx context.Context, id uuid.UUID) (db.Payment, bool, error)
	SetRefundStatus(ctx context.Context, businessID, id uuid.UUID, status string) error
	SetOrderPaymentState(ctx context.Context, businessID, orderID uuid.UUID, state string) error
	// #19: the order lines behind a payment (for per-item refund attribution) + the writer for one
	// apportioned refund line.
	ListOrderLinesForPayment(ctx context.Context, paymentID uuid.UUID) ([]RefundableLine, error)
	InsertRefundLine(ctx context.Context, in RefundLineWrite) error
	// DeleteRefundLines removes one refund's per-item attribution (the provider refused it after the ledger posted).
	DeleteRefundLines(ctx context.Context, refundID uuid.UUID) error
	Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error
}

// RefundableLine is one order line a refund can be apportioned onto (#19).
type RefundableLine struct {
	OrderLineID    uuid.UUID
	ItemID         uuid.UUID
	ItemName       string
	Qty            int32
	LineTotalMinor int64
}

// RefundLineWrite is one apportioned refund line to persist (#19).
type RefundLineWrite struct {
	RefundID    uuid.UUID
	PaymentID   uuid.UUID
	OrderID     *uuid.UUID
	OrderLineID uuid.UUID
	ItemID      uuid.UUID
	ItemName    string
	Qty         int32
	AmountMinor int64
}

// Provider gives the active PaymentProvider (global selection) at call time.
type Provider interface {
	Payment(ctx context.Context) (providers.PaymentProvider, error)
}

// Reconciler is the worker's poll-first settle seam: tick ReconcilePending to verify pending
// payments against the provider (the primary settle channel). *service satisfies it; the worker
// holds this interface so it needn't name the unexported concrete type.
type Reconciler interface {
	ReconcilePending(ctx context.Context, batch int32, backstopOlderThan time.Duration) (int, error)
}

// controllerService is the controllers' surface.
type controllerService interface {
	InitiateCharge(ctx context.Context, businessID uuid.UUID, req InitiateChargeReq) httpx.ServiceResult[PaymentView]
	InitiateGuestCharge(ctx context.Context, tableToken string, req GuestChargeReq) httpx.ServiceResult[PaymentView]
	RecordCash(ctx context.Context, businessID uuid.UUID, req RecordCashReq) httpx.ServiceResult[PaymentView]
	Refund(ctx context.Context, businessID uuid.UUID, req RefundReq) httpx.ServiceResult[PaymentView]
	GetPayment(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[PaymentView]
	ListForOrder(ctx context.Context, businessID, orderID uuid.UUID) httpx.ServiceResult[[]PaymentView]

	// VerifyNow is the on-demand "I've paid" / status path: verify the payment against the provider
	// right now, settle if successful (idempotent), arm the backoff poll if still pending, and return
	// fresh state. Tenant-scoped by businessID.
	VerifyNow(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[PaymentView]

	// VerifyNowByRef is the PUBLIC guest counterpart: verify by the unguessable payment ref the guest
	// holds (no businessID), arm the backoff poll if still pending.
	VerifyNowByRef(ctx context.Context, ref string) httpx.ServiceResult[PaymentView]

	// HandleWebhook verifies the signature then triggers the same idempotent reconcile the poller runs
	// — the webhook is a nudge, not the source of truth. Returns ok to ack 200 fast.
	HandleWebhook(ctx context.Context, provider string, raw []byte, headers map[string]string) httpx.ServiceResult[struct{}]
}

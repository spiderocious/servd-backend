package payment

import (
	"context"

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
	ListForOrder(ctx context.Context, orderID uuid.UUID) ([]db.Payment, error)
	ListForBusiness(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.Payment, error)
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
	MarkSuccessful(ctx context.Context, id uuid.UUID, providerRef *string, feeMinor int64) (db.Payment, bool, error)
	MarkFailed(ctx context.Context, id uuid.UUID) (db.Payment, bool, error)
	SetRefundStatus(ctx context.Context, businessID, id uuid.UUID, status string) error
	SetOrderPaymentState(ctx context.Context, businessID, orderID uuid.UUID, state string) error
	Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error
}

// Provider gives the active PaymentProvider (global selection) at call time.
type Provider interface {
	Payment(ctx context.Context) (providers.PaymentProvider, error)
}

// controllerService is the controllers' surface.
type controllerService interface {
	InitiateCharge(ctx context.Context, businessID uuid.UUID, req InitiateChargeReq) httpx.ServiceResult[PaymentView]
	InitiateGuestCharge(ctx context.Context, tableToken string, req GuestChargeReq) httpx.ServiceResult[PaymentView]
	RecordCash(ctx context.Context, businessID uuid.UUID, req RecordCashReq) httpx.ServiceResult[PaymentView]
	Refund(ctx context.Context, businessID uuid.UUID, req RefundReq) httpx.ServiceResult[PaymentView]
	GetPayment(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[PaymentView]
	ListForOrder(ctx context.Context, orderID uuid.UUID) httpx.ServiceResult[[]PaymentView]

	// HandleWebhook verifies + captures a provider webhook. Returns ok to ack 200 fast; the heavy
	// processing (ledger + state) happens synchronously here but is idempotent on provider_ref.
	HandleWebhook(ctx context.Context, provider string, raw []byte, headers map[string]string) httpx.ServiceResult[struct{}]
}

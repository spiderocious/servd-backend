package payment

import (
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// platformFeeBps is Servd's cut on an order capture, in basis points (RFC §6d.ii platform_fee). A
// flat 3% today; a later version reads it from the business's plan.
const platformFeeBps = 300

// Payment method + status (RFC §3f.i, §3g).
const (
	MethodCard     = "card"
	MethodTransfer = "transfer"
	MethodUSSD     = "ussd"
	MethodCash     = "cash"

	StatusPending    = "pending"
	StatusSuccessful = "successful"
	StatusFailed     = "failed"
	StatusRefunded   = "refunded"
	StatusPartial    = "partial"
)

// --- wire requests ---

// InitiateChargeReq starts a pay-before or pay-at-table card/transfer charge for an order.
type InitiateChargeReq struct {
	OrderID string `json:"orderId"`
	Email   string `json:"email"`
	Method  string `json:"method"` // card | transfer
}

// GuestChargeReq starts a guest-initiated charge for an order the guest holds the ref to (FLAG-23).
// The table token comes from the path; the ref + optional email/method come in the body.
type GuestChargeReq struct {
	Ref    string `json:"ref"`
	Email  string `json:"email"`
	Method string `json:"method"` // card | transfer
}

// RecordCashReq records a staff-collected cash payment for an order.
type RecordCashReq struct {
	OrderID string `json:"orderId"`
}

// RefundReq issues a full or partial refund against a payment.
type RefundReq struct {
	PaymentID   string `json:"paymentId"`
	AmountMinor *int64 `json:"amountMinor"` // nil = full refund
}

// --- wire responses ---

type PaymentView struct {
	ID          string      `json:"id"`
	Ref         string      `json:"ref"`
	OrderID     *string     `json:"orderId"`
	Provider    string      `json:"provider"`
	ProviderRef *string     `json:"providerRef"`
	Method      string      `json:"method"`
	Amount      money.Money `json:"amount"`
	Fee         money.Money `json:"fee"`
	Status      string      `json:"status"`
	HostedURL   *string     `json:"hostedUrl"` // pay-before: where to send the payer
	CreatedAt   string      `json:"createdAt"`
	PaidAt      *string     `json:"paidAt"`
}

// --- mappers ---

func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func toPaymentView(p db.Payment) PaymentView {
	cur := money.Currency(p.Currency)
	v := PaymentView{
		ID:        p.ID.String(),
		Ref:       p.Ref,
		Provider:  p.Provider,
		Method:    p.Method,
		Amount:    money.New(p.AmountMinor, cur),
		Fee:       money.New(p.FeeMinor, cur),
		Status:    p.Status,
		CreatedAt: p.CreatedAt.UTC().Format(time.RFC3339),
		PaidAt:    isoPtr(p.PaidAt),
	}
	if p.OrderID.Valid {
		s := uuid.UUID(p.OrderID.Bytes).String()
		v.OrderID = &s
	}
	v.ProviderRef = p.ProviderRef
	v.HostedURL = p.HostedUrl
	return v
}

package payment

// Outbox event kinds (RFC §8, §6b). order.paid lights up the register + waiter + guest when a
// payment captures (whether by webhook, cash, or recurring charge).
const (
	EventOrderPaid     = "payment.order.paid"
	EventPaymentFailed = "payment.payment.failed"
	EventRefunded      = "payment.payment.refunded"
)

// orderPaidPayload is the SSE body for EventOrderPaid.
type orderPaidPayload struct {
	OrderID      string `json:"orderId"`
	PaymentID    string `json:"paymentId"`
	BranchID     string `json:"branchId,omitempty"`
	PaymentState string `json:"paymentState"`
	Method       string `json:"method"`
	AmountMinor  int64  `json:"amountMinor"`
	Currency     string `json:"currency"`
}

// refundPayload is the SSE body for EventRefunded.
type refundPayload struct {
	OrderID      string `json:"orderId,omitempty"`
	PaymentID    string `json:"paymentId"`
	PaymentState string `json:"paymentState"`
	AmountMinor  int64  `json:"amountMinor"`
	Currency     string `json:"currency"`
}

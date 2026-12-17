package subscription

// Outbox event kinds (RFC §8, §6e). The renewal scheduler and the billing actions emit these so the
// owner's billing screen updates live and dunning emails fire from the worker.
const (
	EventSubRenewed     = "subscription.subscription.renewed"
	EventSubPastDue     = "subscription.subscription.past_due"
	EventSubCancelled   = "subscription.subscription.cancelled"
	EventSubPlanChanged = "subscription.subscription.plan_changed"
	EventInvoicePaid    = "subscription.invoice.paid"
	EventInvoiceFailed  = "subscription.invoice.failed"
)

// subEventPayload is the SSE body for subscription lifecycle events.
type subEventPayload struct {
	SubscriptionID   string `json:"subscriptionId"`
	Status           string `json:"status"`
	PlanCode         string `json:"planCode,omitempty"`
	CurrentPeriodEnd string `json:"currentPeriodEnd,omitempty"`
	FailedCharges    int32  `json:"failedCharges,omitempty"`
}

// invoiceEventPayload is the SSE body for invoice paid/failed.
type invoiceEventPayload struct {
	InvoiceID      string `json:"invoiceId"`
	SubscriptionID string `json:"subscriptionId"`
	Status         string `json:"status"`
	AmountMinor    int64  `json:"amountMinor"`
	Currency       string `json:"currency"`
}

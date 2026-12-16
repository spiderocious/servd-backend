package order

// Outbox event kinds the order module enqueues in-transaction. The worker drains the outbox and
// fans these out over SSE (RFC §4h, §3d.vi). Every kind is <module>.<thing>.<verb>; the worker
// routes by prefix to the right SSE channel (business + branch scoped).
const (
	// EventOrderCreated fires when a guest places an order. Carries the order ref + branch so the
	// register/kitchen screens and the guest tracker light up at once.
	EventOrderCreated = "order.order.created"

	// EventOrderStatusChanged fires on every lifecycle move (incoming→preparing→ready→served, or
	// voided). The guest tracker and register board render from it.
	EventOrderStatusChanged = "order.order.status_changed"

	// EventTicketUpdated fires when a kitchen ticket changes (started, a line ticked, ready). The
	// kitchen display and the badge counts update from it.
	EventTicketUpdated = "order.ticket.updated"
)

// orderCreatedPayload is the SSE body for EventOrderCreated. It is intentionally money-free beyond
// the total so the kitchen view (which never shows money) can ignore the field it doesn't need.
type orderCreatedPayload struct {
	OrderID    string `json:"orderId"`
	Ref        string `json:"ref"`
	BranchID   string `json:"branchId"`
	TableID    string `json:"tableId,omitempty"`
	Status     string `json:"status"`
	TotalMinor int64  `json:"totalMinor"`
	Currency   string `json:"currency"`
	LineCount  int    `json:"lineCount"`
}

// orderStatusPayload is the SSE body for EventOrderStatusChanged.
type orderStatusPayload struct {
	OrderID  string `json:"orderId"`
	Ref      string `json:"ref"`
	BranchID string `json:"branchId"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"` // "auto" when the 30s worker advanced it
}

// ticketPayload is the SSE body for EventTicketUpdated.
type ticketPayload struct {
	TicketID string `json:"ticketId"`
	OrderID  string `json:"orderId"`
	OrderRef string `json:"orderRef"`
	BranchID string `json:"branchId"`
	Status   string `json:"status"`
}

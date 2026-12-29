package call

// Outbox event kinds (RFC §8, §8d.ii). The worker fans these out over SSE. call.created reaches
// every waiter covering the area; the first accept drops it from the others.
const (
	EventCallCreated   = "call.call.created"
	EventCallAccepted  = "call.call.accepted"
	EventCallPassed    = "call.call.passed"
	EventCallDone      = "call.call.done"
	EventCallCancelled = "call.call.cancelled"
	// EventCallUnattended: every on-shift staffer passed the call (or nobody is on shift) — alerts the manager (A-04).
	EventCallUnattended = "call.call.unattended"
)

// callPayload is the SSE body for every call.* event. The waiter board keys routing off areaId;
// the guest modal keys off the call id it holds.
type callPayload struct {
	CallID     string `json:"callId"`
	BranchID   string `json:"branchId"`
	AreaID     string `json:"areaId,omitempty"`
	TableID    string `json:"tableId,omitempty"`
	Status     string `json:"status"`
	Source     string `json:"source"`
	AcceptedBy string `json:"acceptedBy,omitempty"`
}

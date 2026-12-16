package payout

// Outbox event kinds (RFC §8, §6h). These light up the owner's payouts screen as a payout moves
// through request → approval → transfer → completion, and fire the receipt email from the worker.
const (
	EventPayoutRequested = "payout.payout.requested"
	EventPayoutApproved  = "payout.payout.approved"
	EventPayoutRejected  = "payout.payout.rejected"
	EventPayoutCompleted = "payout.payout.completed"
	EventPayoutFailed    = "payout.payout.failed"
)

// payoutEventPayload is the SSE body for payout lifecycle events.
type payoutEventPayload struct {
	PayoutID    string `json:"payoutId"`
	Status      string `json:"status"`
	AmountMinor int64  `json:"amountMinor"`
	Currency    string `json:"currency"`
	Reason      string `json:"reason,omitempty"`
}

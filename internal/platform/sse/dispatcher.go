// SSE dispatcher: bridges drained outbox events to the hub's Redis channels. It is the outbox
// Dispatcher for realtime events. Scope keys decide who receives an event (RFC §8c catalogue):
// kitchen/owner/waiter streams are branch-scoped; a guest order stream is keyed by order ref.
package sse

import (
	"context"
	"encoding/json"

	"servd/backend/internal/platform/outbox"
)

// Dispatcher routes outbox events to SSE scope keys and publishes them via the hub.
type Dispatcher struct {
	hub *Hub
}

// NewDispatcher builds the SSE dispatcher.
func NewDispatcher(hub *Hub) *Dispatcher { return &Dispatcher{hub: hub} }

// Dispatch implements outbox.Dispatcher. It is idempotent at the delivery layer (publishing the
// same event twice just re-notifies; clients dedupe on the message id).
func (d *Dispatcher) Dispatch(ctx context.Context, e outbox.Event) error {
	for _, key := range scopeKeysFor(e) {
		if err := d.hub.Publish(ctx, key, e.Kind, e.Payload); err != nil {
			return err
		}
	}
	return nil
}

// scopeKeysFor maps an event to the channels that should receive it. A branch-scoped event goes
// to that branch's stream; a guest-targeted event (carrying an orderRef/tableToken in payload)
// also goes to that guest's channel.
func scopeKeysFor(e outbox.Event) []string {
	var keys []string
	if e.BranchID != nil {
		keys = append(keys, "branch:"+e.BranchID.String())
	}
	if e.BusinessID != nil {
		keys = append(keys, "business:"+e.BusinessID.String())
	}
	// guest-facing events carry a tracking key in the payload
	var p struct {
		OrderRef   string `json:"orderRef"`
		TableToken string `json:"tableToken"`
	}
	if json.Unmarshal(e.Payload, &p) == nil {
		if p.OrderRef != "" {
			keys = append(keys, "order:"+p.OrderRef)
		}
		if p.TableToken != "" {
			keys = append(keys, "table:"+p.TableToken)
		}
	}
	return keys
}

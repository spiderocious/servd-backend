package call

import (
	"time"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
)

// guestCallThrottle is the minimum gap between two guest calls for the same table (RFC §3e.i:
// one guest call per table / 2 min). Kitchen "order is late" calls are exempt.
const guestCallThrottle = 2 * time.Minute

// defaultEstimateSeconds is the server's shown estimate for how soon a waiter will arrive. A flat
// value today; a later version can derive it from live waiter load (RFC §8d.ii estimate).
const defaultEstimateSeconds = 90

// Call lifecycle (RFC §3g.iii).
const (
	StatusWaiting   = "waiting"
	StatusAccepted  = "accepted"
	StatusDone      = "done"
	StatusCancelled = "cancelled"

	SourceGuest   = "guest"
	SourceKitchen = "kitchen"
	SourceStaff   = "staff" // a waiter/staffer raising a "call for help" to the floor (RFC §3e; FE "Call for help")
)

// --- wire requests ---

// CreateCallReq is the guest "call a waiter" body (POST /calls/:tableToken). reason + optional note;
// the table/branch/area come from the token scope, not the body.
type CreateCallReq struct {
	ReasonID *string `json:"reasonId"`
	Note     *string `json:"note"`
}

// PassCallReq optionally records why a waiter passed a call back.
type PassCallReq struct {
	Reason *string `json:"reason"`
}

// --- wire responses ---

// CallView is the staff/owner view of a call, with the derived "taking longer" flag + response time.
type CallView struct {
	ID              string  `json:"id"`
	BranchID        string  `json:"branchId"`
	TableID         *string `json:"tableId"`
	AreaID          *string `json:"areaId"`
	Status          string  `json:"status"`
	ReasonID        *string `json:"reasonId"`
	ReasonLabel     *string `json:"reasonLabel"`
	Note            *string `json:"note"`
	Source          string  `json:"source"`
	EstimateSeconds int32   `json:"estimateSeconds"`
	TakingLonger    bool    `json:"takingLonger"` // derived: waiting past the estimate
	AcceptedBy      *string `json:"acceptedBy"`
	LinkedOrderID   *string `json:"linkedOrderId"`
	ResponseSeconds *int64  `json:"responseSeconds"` // accepted_at − created_at, nil until accepted
	CreatedAt       string  `json:"createdAt"`
	AcceptedAt      *string `json:"acceptedAt"`
	DoneAt          *string `json:"doneAt"`
	CancelledAt     *string `json:"cancelledAt"`
}

// CallGuestView is the guest modal view — status + estimate only, no staff identity.
type CallGuestView struct {
	ID              string `json:"id"`
	Status          string `json:"status"`
	EstimateSeconds int32  `json:"estimateSeconds"`
	TakingLonger    bool   `json:"takingLonger"`
	CreatedAt       string `json:"createdAt"`
	// Display data for the guest modal (all best-effort; empty/nil when unknown).
	ReasonLabel *string `json:"reasonLabel"` // "Get the bill"
	TableLabel  string  `json:"tableLabel"`  // "2" — the guest app renders "Table 2"
	WaiterName  string  `json:"waiterName"`  // first name of the accepting waiter, "" until accepted
	AcceptedAt  *string `json:"acceptedAt"`
	DoneAt      *string `json:"doneAt"`
}

// --- mappers ---

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }
func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

// takingLonger is true when a still-waiting call has outlived its estimate (RFC §3g.iii derived
// `taking_longer`). Computed from the server clock, never stored.
func takingLonger(c db.Call) bool {
	if c.Status != StatusWaiting {
		return false
	}
	deadline := c.CreatedAt.Add(time.Duration(c.EstimateSeconds) * time.Second)
	return time.Now().After(deadline)
}

func toCallView(c db.Call, reasonLabel *string) CallView {
	v := CallView{
		ID:              c.ID.String(),
		BranchID:        c.BranchID.String(),
		Status:          c.Status,
		ReasonLabel:     reasonLabel,
		Note:            c.Note,
		Source:          c.Source,
		EstimateSeconds: c.EstimateSeconds,
		TakingLonger:    takingLonger(c),
		CreatedAt:       iso(c.CreatedAt),
		AcceptedAt:      isoPtr(c.AcceptedAt),
		DoneAt:          isoPtr(c.DoneAt),
		CancelledAt:     isoPtr(c.CancelledAt),
	}
	if c.TableID.Valid {
		s := uuid.UUID(c.TableID.Bytes).String()
		v.TableID = &s
	}
	if c.AreaID.Valid {
		s := uuid.UUID(c.AreaID.Bytes).String()
		v.AreaID = &s
	}
	if c.ReasonID.Valid {
		s := uuid.UUID(c.ReasonID.Bytes).String()
		v.ReasonID = &s
	}
	if c.AcceptedBy.Valid {
		s := uuid.UUID(c.AcceptedBy.Bytes).String()
		v.AcceptedBy = &s
	}
	if c.LinkedOrderID.Valid {
		s := uuid.UUID(c.LinkedOrderID.Bytes).String()
		v.LinkedOrderID = &s
	}
	if c.AcceptedAt != nil {
		rs := int64(c.AcceptedAt.Sub(c.CreatedAt).Seconds())
		v.ResponseSeconds = &rs
	}
	return v
}

func toGuestView(c db.Call) CallGuestView {
	return CallGuestView{
		ID:              c.ID.String(),
		Status:          c.Status,
		EstimateSeconds: c.EstimateSeconds,
		TakingLonger:    takingLonger(c),
		CreatedAt:       iso(c.CreatedAt),
		AcceptedAt:      isoPtr(c.AcceptedAt),
		DoneAt:          isoPtr(c.DoneAt),
	}
}

// firstName is the waiter's first name — the modal says "Tunde is on the way", never a full name.
func firstName(full string) string {
	for i, r := range full {
		if r == ' ' {
			return full[:i]
		}
	}
	return full
}

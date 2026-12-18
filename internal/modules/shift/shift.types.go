package shift

import (
	"time"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
)

// Shift state (RFC §3e.ii, §3g).
const (
	StateScheduled = "scheduled"
	StateOn        = "on"
	StateBreak     = "break"
	StateOff       = "off"
)

// --- wire requests ---

// ScheduleReq assigns a shift ahead of time (owner). start/end are ISO-8601; areas are area ids.
type ScheduleReq struct {
	UserID         string   `json:"userId"`
	BranchID       string   `json:"branchId"`
	ScheduledStart *string  `json:"scheduledStart"`
	ScheduledEnd   *string  `json:"scheduledEnd"`
	AreasPlanned   []string `json:"areasPlanned"`
}

// StartReq signs a waiter in. BranchID is required when there's no scheduled shift to start from.
type StartReq struct {
	ShiftID      *string  `json:"shiftId"`  // the scheduled shift to turn on, if any
	BranchID     *string  `json:"branchId"` // for an ad-hoc start (no pre-assignment)
	AreasTonight []string `json:"areasTonight"`
}

// BreakReq optionally names who's covering during the break, and how long the break is (GAP 11).
// Minutes drives the waiter UI countdown; nil minutes = an open-ended "until I'm back" break.
type BreakReq struct {
	CoverUserID *string `json:"coverUserId"`
	Minutes     *int32  `json:"minutes"`
}

// EndReq optionally names the colleague who takes over this waiter's open tables at end of shift
// (GAP 8) — recorded on the shift and applied as the new owner of the waiter's open table sessions.
type EndReq struct {
	HandoverUserID *string `json:"handoverUserId"`
}

// --- wire responses ---

type ShiftView struct {
	ID             string   `json:"id"`
	UserID         string   `json:"userId"`
	BranchID       string   `json:"branchId"`
	State          string   `json:"state"`
	ScheduledStart *string  `json:"scheduledStart"`
	ScheduledEnd   *string  `json:"scheduledEnd"`
	AreasPlanned   []string `json:"areasPlanned"`
	AreasTonight   []string `json:"areasTonight"`
	StartedAt      *string  `json:"startedAt"`
	BreakStartedAt *string  `json:"breakStartedAt"`
	BreakMinutes   *int32   `json:"breakMinutes"` // GAP 11: planned break length; null = open-ended
	CoverUserID    *string  `json:"coverUserId"`
	HandoverUserID *string  `json:"handoverUserId"` // GAP 8: who took over at end of shift
	EndsAt         *string  `json:"endsAt"`
}

// RosterEntryView is one teammate currently on shift at a branch (GAP 10) — who's working, their
// state (on/break), and the areas they're covering — for the break-cover and hand-off pickers.
type RosterEntryView struct {
	UserID       string   `json:"userId"`
	Name         string   `json:"name"`
	State        string   `json:"state"` // on | break
	AreasTonight []string `json:"areasTonight"`
	StartedAt    *string  `json:"startedAt"`
}

// MeView is the waiter "Me" screen: the current live shift (if any) + the next scheduled one.
type MeView struct {
	Current *ShiftView `json:"current"`
	Next    *ShiftView `json:"next"`
}

// --- mappers ---

func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func toView(s db.Shift) ShiftView {
	v := ShiftView{
		ID:             s.ID.String(),
		UserID:         s.UserID.String(),
		BranchID:       s.BranchID.String(),
		State:          s.State,
		ScheduledStart: isoPtr(s.ScheduledStart),
		ScheduledEnd:   isoPtr(s.ScheduledEnd),
		AreasPlanned:   nonNil(s.AreasPlanned),
		AreasTonight:   nonNil(s.AreasTonight),
		StartedAt:      isoPtr(s.StartedAt),
		BreakStartedAt: isoPtr(s.BreakStartedAt),
		BreakMinutes:   s.BreakMinutes,
		EndsAt:         isoPtr(s.EndsAt),
	}
	if s.CoverUserID.Valid {
		cu := uuid.UUID(s.CoverUserID.Bytes).String()
		v.CoverUserID = &cu
	}
	if s.HandoverUserID.Valid {
		hu := uuid.UUID(s.HandoverUserID.Bytes).String()
		v.HandoverUserID = &hu
	}
	return v
}

func viewPtr(s db.Shift) *ShiftView {
	v := toView(s)
	return &v
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

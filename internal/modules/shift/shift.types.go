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

// BreakReq optionally names who's covering during the break.
type BreakReq struct {
	CoverUserID *string `json:"coverUserId"`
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
	CoverUserID    *string  `json:"coverUserId"`
	EndsAt         *string  `json:"endsAt"`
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
		EndsAt:         isoPtr(s.EndsAt),
	}
	if s.CoverUserID.Valid {
		cu := uuid.UUID(s.CoverUserID.Bytes).String()
		v.CoverUserID = &cu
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

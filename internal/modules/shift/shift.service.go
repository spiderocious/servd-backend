package shift

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

type service struct {
	repo Repository
	log  *slog.Logger
}

func NewService(repo Repository, log *slog.Logger) *service { return &service{repo: repo, log: log} }

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// parseTime parses an optional ISO-8601 string. Returns (nil,true) for nil/empty, (t,true) on a
// good parse, (nil,false) on a bad one.
func parseTime(s *string) (*time.Time, bool) {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil, true
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(*s))
	if err != nil {
		return nil, false
	}
	return &t, true
}

func parseAreas(ss []string) ([]string, bool) {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		if _, err := uuid.Parse(strings.TrimSpace(s)); err != nil {
			return nil, false
		}
		out = append(out, strings.TrimSpace(s))
	}
	return out, true
}

// ============================ owner schedule ============================

func (s *service) Schedule(ctx context.Context, businessID uuid.UUID, req ScheduleReq) httpx.ServiceResult[ShiftView] {
	userID, err := uuid.Parse(strings.TrimSpace(req.UserID))
	if err != nil {
		return failFields[ShiftView](CodeValidation, map[string]string{"userId": "invalid"})
	}
	branchID, err := uuid.Parse(strings.TrimSpace(req.BranchID))
	if err != nil {
		return failFields[ShiftView](CodeValidation, map[string]string{"branchId": "invalid"})
	}
	start, ok := parseTime(req.ScheduledStart)
	if !ok {
		return failFields[ShiftView](CodeValidation, map[string]string{"scheduledStart": "invalid"})
	}
	end, ok := parseTime(req.ScheduledEnd)
	if !ok {
		return failFields[ShiftView](CodeValidation, map[string]string{"scheduledEnd": "invalid"})
	}
	if start != nil && end != nil && !end.After(*start) {
		return fail[ShiftView](CodeBadWindow)
	}
	areas, ok := parseAreas(req.AreasPlanned)
	if !ok {
		return failFields[ShiftView](CodeValidation, map[string]string{"areasPlanned": "invalid area id"})
	}
	// Tenant guard (F-010): the staff member and the branch must both belong to the caller's business.
	if ok, err := s.repo.UserInBusiness(ctx, businessID, userID); err != nil {
		return persist[ShiftView]("check schedule user", err)
	} else if !ok {
		return fail[ShiftView](codes.Forbidden)
	}
	if ok, err := s.repo.BranchInBusiness(ctx, businessID, branchID); err != nil {
		return persist[ShiftView]("check schedule branch", err)
	} else if !ok {
		return fail[ShiftView](codes.Forbidden)
	}
	row, err := s.repo.ScheduleShift(ctx, businessID, userID, branchID, start, end, areas)
	if err != nil {
		return persist[ShiftView]("schedule shift", err)
	}
	return httpx.Ok(toView(row), CodeScheduled)
}

func (s *service) ListSchedule(ctx context.Context, businessID, branchID uuid.UUID, from, to string) httpx.ServiceResult[[]ShiftView] {
	fromT, ok := parseTime(&from)
	if !ok {
		return failFields[[]ShiftView](CodeValidation, map[string]string{"from": "invalid"})
	}
	toT, ok := parseTime(&to)
	if !ok {
		return failFields[[]ShiftView](CodeValidation, map[string]string{"to": "invalid"})
	}
	// default window: a 30-day span around now when unspecified.
	now := time.Now().UTC()
	if fromT == nil {
		f := now.AddDate(0, 0, -1)
		fromT = &f
	}
	if toT == nil {
		t := now.AddDate(0, 0, 30)
		toT = &t
	}
	rows, err := s.repo.ListScheduled(ctx, businessID, branchID, fromT, toT)
	if err != nil {
		return persist[[]ShiftView]("list schedule", err)
	}
	out := make([]ShiftView, 0, len(rows))
	for _, r := range rows {
		out = append(out, toView(r))
	}
	return httpx.Ok(out, CodeScheduleList)
}

func (s *service) UpdateSchedule(ctx context.Context, businessID, id uuid.UUID, req ScheduleReq) httpx.ServiceResult[ShiftView] {
	start, ok := parseTime(req.ScheduledStart)
	if !ok {
		return failFields[ShiftView](CodeValidation, map[string]string{"scheduledStart": "invalid"})
	}
	end, ok := parseTime(req.ScheduledEnd)
	if !ok {
		return failFields[ShiftView](CodeValidation, map[string]string{"scheduledEnd": "invalid"})
	}
	if start != nil && end != nil && !end.After(*start) {
		return fail[ShiftView](CodeBadWindow)
	}
	areas, ok := parseAreas(req.AreasPlanned)
	if !ok {
		return failFields[ShiftView](CodeValidation, map[string]string{"areasPlanned": "invalid area id"})
	}
	row, found, err := s.repo.UpdateScheduled(ctx, businessID, id, start, end, areas)
	if err != nil {
		return persist[ShiftView]("update schedule", err)
	}
	if !found {
		// either gone or no longer 'scheduled'
		if _, exists, _ := s.repo.GetShift(ctx, businessID, id); !exists {
			return fail[ShiftView](CodeNotFound)
		}
		return fail[ShiftView](CodeNotScheduled)
	}
	return httpx.Ok(toView(row), CodeScheduleUpdated)
}

func (s *service) DeleteSchedule(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[ShiftView] {
	cur, found, err := s.repo.GetShift(ctx, businessID, id)
	if err != nil {
		return persist[ShiftView]("get shift", err)
	}
	if !found {
		return fail[ShiftView](CodeNotFound)
	}
	if cur.State != StateScheduled {
		return fail[ShiftView](CodeNotScheduled)
	}
	if err := s.repo.DeleteScheduled(ctx, businessID, id); err != nil {
		return persist[ShiftView]("delete schedule", err)
	}
	return httpx.Ok(toView(cur), CodeScheduleDeleted)
}

// ============================ waiter me ============================

func (s *service) Me(ctx context.Context, userID uuid.UUID) httpx.ServiceResult[MeView] {
	var out MeView
	if cur, found, err := s.repo.CurrentForUser(ctx, userID); err != nil {
		return persist[MeView]("current shift", err)
	} else if found {
		out.Current = viewPtr(cur)
	}
	if next, found, err := s.repo.NextScheduledForUser(ctx, userID); err != nil {
		return persist[MeView]("next shift", err)
	} else if found {
		out.Next = viewPtr(next)
	}
	return httpx.Ok(out, CodeMe)
}

// Start signs a waiter in: turn on a scheduled shift if shiftId is given, else start an ad-hoc one.
// The one-live-shift-per-user index means a second concurrent start is a clean conflict.
func (s *service) Start(ctx context.Context, businessID, userID uuid.UUID, req StartReq) httpx.ServiceResult[ShiftView] {
	// already on a live shift?
	if _, found, err := s.repo.CurrentForUser(ctx, userID); err != nil {
		return persist[ShiftView]("current shift", err)
	} else if found {
		return fail[ShiftView](CodeAlreadyOnShift)
	}
	areas, ok := parseAreas(req.AreasTonight)
	if !ok {
		return failFields[ShiftView](CodeValidation, map[string]string{"areasTonight": "invalid area id"})
	}

	// turn on a pre-assigned scheduled shift
	if req.ShiftID != nil && strings.TrimSpace(*req.ShiftID) != "" {
		id, err := uuid.Parse(strings.TrimSpace(*req.ShiftID))
		if err != nil {
			return failFields[ShiftView](CodeValidation, map[string]string{"shiftId": "invalid"})
		}
		row, found, err := s.repo.StartScheduled(ctx, businessID, id, areas)
		if err != nil {
			if s.repo.IsUniqueViolation(err) {
				return fail[ShiftView](CodeAlreadyOnShift)
			}
			return persist[ShiftView]("start scheduled shift", err)
		}
		if !found {
			if _, exists, _ := s.repo.GetShift(ctx, businessID, id); !exists {
				return fail[ShiftView](CodeNotFound)
			}
			return fail[ShiftView](CodeNotScheduled)
		}
		return httpx.Ok(toView(row), CodeStarted)
	}

	// ad-hoc start — needs a branch
	if req.BranchID == nil || strings.TrimSpace(*req.BranchID) == "" {
		return failFields[ShiftView](CodeValidation, map[string]string{"branchId": "required for an ad-hoc start"})
	}
	branchID, err := uuid.Parse(strings.TrimSpace(*req.BranchID))
	if err != nil {
		return failFields[ShiftView](CodeValidation, map[string]string{"branchId": "invalid"})
	}
	row, _, err := s.repo.StartAdhoc(ctx, businessID, userID, branchID, areas)
	if err != nil {
		if s.repo.IsUniqueViolation(err) {
			return fail[ShiftView](CodeAlreadyOnShift)
		}
		return persist[ShiftView]("start ad-hoc shift", err)
	}
	return httpx.Ok(toView(row), CodeStarted)
}

func (s *service) Break(ctx context.Context, businessID, userID uuid.UUID, req BreakReq) httpx.ServiceResult[ShiftView] {
	cur, found, err := s.repo.CurrentForUser(ctx, userID)
	if err != nil {
		return persist[ShiftView]("current shift", err)
	}
	if !found || cur.State != StateOn {
		return fail[ShiftView](CodeNotOnShift)
	}
	var cover *uuid.UUID
	if req.CoverUserID != nil && strings.TrimSpace(*req.CoverUserID) != "" {
		cu, err := uuid.Parse(strings.TrimSpace(*req.CoverUserID))
		if err != nil {
			return failFields[ShiftView](CodeValidation, map[string]string{"coverUserId": "invalid"})
		}
		cover = &cu
	}
	// GAP 11: optional break length. Reject a non-positive duration rather than storing a nonsense
	// countdown; nil stays an open-ended break.
	if req.Minutes != nil && *req.Minutes <= 0 {
		return failFields[ShiftView](CodeValidation, map[string]string{"minutes": "must be positive"})
	}
	row, ok, err := s.repo.Break(ctx, businessID, cur.ID, cover, req.Minutes)
	if err != nil {
		return persist[ShiftView]("break shift", err)
	}
	if !ok {
		return fail[ShiftView](CodeNotOnShift)
	}
	return httpx.Ok(toView(row), CodeBreak)
}

func (s *service) Resume(ctx context.Context, businessID, userID uuid.UUID) httpx.ServiceResult[ShiftView] {
	cur, found, err := s.repo.CurrentForUser(ctx, userID)
	if err != nil {
		return persist[ShiftView]("current shift", err)
	}
	if !found || cur.State != StateBreak {
		return fail[ShiftView](CodeNotOnBreak)
	}
	row, ok, err := s.repo.Resume(ctx, businessID, cur.ID)
	if err != nil {
		return persist[ShiftView]("resume shift", err)
	}
	if !ok {
		return fail[ShiftView](CodeNotOnBreak)
	}
	return httpx.Ok(toView(row), CodeResumed)
}

func (s *service) End(ctx context.Context, businessID, userID uuid.UUID, req EndReq) httpx.ServiceResult[ShiftView] {
	cur, found, err := s.repo.CurrentForUser(ctx, userID)
	if err != nil {
		return persist[ShiftView]("current shift", err)
	}
	if !found {
		return fail[ShiftView](CodeNotOnShift)
	}
	// GAP 8: optional end-of-shift hand-off target. Recorded on the shift here; the actual transfer
	// of the waiter's open tables to this colleague is an order-domain action (the floor assign
	// endpoint), kept there so the shift module doesn't reach across the module seam into orders.
	var handover *uuid.UUID
	if req.HandoverUserID != nil && strings.TrimSpace(*req.HandoverUserID) != "" {
		hu, err := uuid.Parse(strings.TrimSpace(*req.HandoverUserID))
		if err != nil {
			return failFields[ShiftView](CodeValidation, map[string]string{"handoverUserId": "invalid"})
		}
		handover = &hu
	}
	row, ok, err := s.repo.End(ctx, businessID, cur.ID, handover)
	if err != nil {
		return persist[ShiftView]("end shift", err)
	}
	if !ok {
		return fail[ShiftView](CodeNotOnShift)
	}
	return httpx.Ok(toView(row), CodeEnded)
}

// Roster (GAP 10) lists everyone currently on shift at a branch — the colleague picker behind break
// cover and end-of-shift hand-off.
func (s *service) Roster(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]RosterEntryView] {
	rows, err := s.repo.ListActiveForBranch(ctx, businessID, branchID)
	if err != nil {
		return persist[[]RosterEntryView]("roster", err)
	}
	out := make([]RosterEntryView, 0, len(rows))
	for _, r := range rows {
		out = append(out, RosterEntryView{
			UserID:       r.UserID.String(),
			Name:         r.UserName,
			State:        r.State,
			AreasTonight: nonNil(r.AreasTonight),
			StartedAt:    isoPtr(r.StartedAt),
		})
	}
	return httpx.Ok(out, CodeRoster)
}

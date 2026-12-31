package shift

import (
	"context"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// fakeRepo is an in-memory shift Repository. It models the one-live-shift-per-user invariant: a
// second StartAdhoc/StartScheduled while a live shift exists returns the unique-violation error.
type fakeRepo struct {
	shifts map[uuid.UUID]db.Shift
	unique bool // next write should report a unique violation
	// tenant ownership (F-010): id → owning business. An id that is not registered is treated as the
	// caller's own, so older tests that use random ids keep working; tenant tests register owners.
	userBiz   map[uuid.UUID]uuid.UUID
	branchBiz map[uuid.UUID]uuid.UUID
}

func newFake() *fakeRepo {
	return &fakeRepo{shifts: map[uuid.UUID]db.Shift{}, userBiz: map[uuid.UUID]uuid.UUID{}, branchBiz: map[uuid.UUID]uuid.UUID{}}
}

func (f *fakeRepo) UserInBusiness(ctx context.Context, biz, user uuid.UUID) (bool, error) {
	owner, known := f.userBiz[user]
	return !known || owner == biz, nil
}

func (f *fakeRepo) BranchInBusiness(ctx context.Context, biz, branch uuid.UUID) (bool, error) {
	owner, known := f.branchBiz[branch]
	return !known || owner == biz, nil
}

var errUnique = &fakeUniqueErr{}

type fakeUniqueErr struct{}

func (*fakeUniqueErr) Error() string { return "unique_violation" }

func (f *fakeRepo) IsUniqueViolation(err error) bool { return err == errUnique }

func (f *fakeRepo) liveFor(user uuid.UUID) (db.Shift, bool) {
	for _, s := range f.shifts {
		if s.UserID == user && (s.State == StateOn || s.State == StateBreak) {
			return s, true
		}
	}
	return db.Shift{}, false
}

func (f *fakeRepo) ScheduleShift(ctx context.Context, biz, user, branch uuid.UUID, start, end *time.Time, areas []string) (db.Shift, error) {
	s := db.Shift{ID: uuid.New(), BusinessID: biz, UserID: user, BranchID: branch, State: StateScheduled,
		ScheduledStart: start, ScheduledEnd: end, AreasPlanned: areas}
	f.shifts[s.ID] = s
	return s, nil
}
func (f *fakeRepo) GetShift(ctx context.Context, biz, id uuid.UUID) (db.Shift, bool, error) {
	s, ok := f.shifts[id]
	if !ok || s.BusinessID != biz {
		return db.Shift{}, false, nil
	}
	return s, true, nil
}
func (f *fakeRepo) UpdateScheduled(ctx context.Context, biz, id uuid.UUID, start, end *time.Time, areas []string) (db.Shift, bool, error) {
	s, ok := f.shifts[id]
	if !ok || s.BusinessID != biz || s.State != StateScheduled {
		return db.Shift{}, false, nil
	}
	s.ScheduledStart, s.ScheduledEnd, s.AreasPlanned = start, end, areas
	f.shifts[id] = s
	return s, true, nil
}
func (f *fakeRepo) DeleteScheduled(ctx context.Context, biz, id uuid.UUID) error {
	delete(f.shifts, id)
	return nil
}
func (f *fakeRepo) ListScheduled(ctx context.Context, biz, branch uuid.UUID, from, to *time.Time) ([]db.Shift, error) {
	out := []db.Shift{}
	for _, s := range f.shifts {
		if s.BusinessID == biz && s.BranchID == branch && s.ScheduledStart != nil {
			out = append(out, s)
		}
	}
	return out, nil
}
func (f *fakeRepo) CurrentForUser(ctx context.Context, user uuid.UUID) (db.Shift, bool, error) {
	s, ok := f.liveFor(user)
	return s, ok, nil
}
func (f *fakeRepo) NextScheduledForUser(ctx context.Context, user uuid.UUID) (db.Shift, bool, error) {
	for _, s := range f.shifts {
		if s.UserID == user && s.State == StateScheduled {
			return s, true, nil
		}
	}
	return db.Shift{}, false, nil
}
func (f *fakeRepo) StartScheduled(ctx context.Context, biz, id uuid.UUID, areas []string) (db.Shift, bool, error) {
	s, ok := f.shifts[id]
	if !ok || s.BusinessID != biz || s.State != StateScheduled {
		return db.Shift{}, false, nil
	}
	if _, live := f.liveFor(s.UserID); live {
		return db.Shift{}, false, errUnique
	}
	now := time.Now().UTC()
	s.State, s.StartedAt, s.AreasTonight = StateOn, &now, areas
	f.shifts[id] = s
	return s, true, nil
}
func (f *fakeRepo) StartAdhoc(ctx context.Context, biz, user, branch uuid.UUID, areas []string) (db.Shift, bool, error) {
	if _, live := f.liveFor(user); live {
		return db.Shift{}, false, errUnique
	}
	now := time.Now().UTC()
	s := db.Shift{ID: uuid.New(), BusinessID: biz, UserID: user, BranchID: branch, State: StateOn, StartedAt: &now, AreasTonight: areas}
	f.shifts[s.ID] = s
	return s, true, nil
}
func (f *fakeRepo) Break(ctx context.Context, biz, id uuid.UUID, cover *uuid.UUID, minutes *int32) (db.Shift, bool, error) {
	s, ok := f.shifts[id]
	if !ok || s.BusinessID != biz || s.State != StateOn {
		return db.Shift{}, false, nil
	}
	now := time.Now().UTC()
	s.State, s.BreakStartedAt, s.BreakMinutes = StateBreak, &now, minutes
	if cover != nil {
		s.CoverUserID = pgtype.UUID{Bytes: *cover, Valid: true}
	}
	f.shifts[id] = s
	return s, true, nil
}
func (f *fakeRepo) Resume(ctx context.Context, biz, id uuid.UUID) (db.Shift, bool, error) {
	s, ok := f.shifts[id]
	if !ok || s.BusinessID != biz || s.State != StateBreak {
		return db.Shift{}, false, nil
	}
	s.State, s.BreakStartedAt, s.BreakMinutes, s.CoverUserID = StateOn, nil, nil, pgtype.UUID{}
	f.shifts[id] = s
	return s, true, nil
}
func (f *fakeRepo) End(ctx context.Context, biz, id uuid.UUID, handover *uuid.UUID) (db.Shift, bool, error) {
	s, ok := f.shifts[id]
	if !ok || s.BusinessID != biz || (s.State != StateOn && s.State != StateBreak) {
		return db.Shift{}, false, nil
	}
	now := time.Now().UTC()
	s.State, s.EndsAt = StateOff, &now
	if handover != nil {
		s.HandoverUserID = pgtype.UUID{Bytes: *handover, Valid: true}
	}
	f.shifts[id] = s
	return s, true, nil
}

func (f *fakeRepo) ListActiveForBranch(ctx context.Context, biz, branch uuid.UUID) ([]db.ListActiveShiftsForBranchRow, error) {
	out := []db.ListActiveShiftsForBranchRow{}
	for _, s := range f.shifts {
		if s.BusinessID == biz && s.BranchID == branch && (s.State == StateOn || s.State == StateBreak) {
			out = append(out, db.ListActiveShiftsForBranchRow{
				ID: s.ID, BusinessID: s.BusinessID, UserID: s.UserID, BranchID: s.BranchID,
				State: s.State, AreasTonight: s.AreasTonight, StartedAt: s.StartedAt, UserName: "Teammate",
			})
		}
	}
	return out, nil
}

func assertFail[T any](t *testing.T, r httpx.ServiceResult[T], want codes.Code) {
	t.Helper()
	if r.IsOk() {
		t.Fatalf("expected failure %s, got ok", want.Identity)
	}
	if got := r.Failure().Code.Identity; got != want.Identity {
		t.Fatalf("code = %s, want %s", got, want.Identity)
	}
}

func TestSchedule_BadWindow(t *testing.T) {
	svc := NewService(newFake(), nil)
	biz, user, branch := uuid.New(), uuid.New(), uuid.New()
	start := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	end := time.Now().Add(time.Hour).UTC().Format(time.RFC3339) // before start
	res := svc.Schedule(context.Background(), biz, ScheduleReq{UserID: user.String(), BranchID: branch.String(), ScheduledStart: &start, ScheduledEnd: &end})
	assertFail(t, res, CodeBadWindow)
}

func TestSchedule_ThenStartTurnsItOn(t *testing.T) {
	repo := newFake()
	svc := NewService(repo, nil)
	biz, user, branch := uuid.New(), uuid.New(), uuid.New()
	sched := svc.Schedule(context.Background(), biz, ScheduleReq{UserID: user.String(), BranchID: branch.String()})
	if !sched.IsOk() || sched.Value().State != StateScheduled {
		t.Fatalf("schedule failed: %+v", sched)
	}
	shiftID := sched.Value().ID
	res := svc.Start(context.Background(), biz, user, StartReq{ShiftID: &shiftID})
	if !res.IsOk() || res.Value().State != StateOn {
		t.Fatalf("start failed: %+v", res)
	}
	if res.Value().ID != shiftID {
		t.Fatalf("start should keep the scheduled shift's id")
	}
}

func TestStart_AdhocNeedsBranch(t *testing.T) {
	svc := NewService(newFake(), nil)
	biz, user := uuid.New(), uuid.New()
	res := svc.Start(context.Background(), biz, user, StartReq{}) // no shiftId, no branch
	assertFail(t, res, CodeValidation)
}

func TestStart_SecondIsConflict(t *testing.T) {
	svc := NewService(newFake(), nil)
	biz, user, branch := uuid.New(), uuid.New(), uuid.New()
	b := branch.String()
	if r := svc.Start(context.Background(), biz, user, StartReq{BranchID: &b}); !r.IsOk() {
		t.Fatalf("first start failed: %s", r.Failure().Code.Identity)
	}
	assertFail(t, svc.Start(context.Background(), biz, user, StartReq{BranchID: &b}), CodeAlreadyOnShift)
}

func TestBreakResumeEnd_Flow(t *testing.T) {
	svc := NewService(newFake(), nil)
	biz, user, branch := uuid.New(), uuid.New(), uuid.New()
	b := branch.String()
	svc.Start(context.Background(), biz, user, StartReq{BranchID: &b})

	if r := svc.Break(context.Background(), biz, user, BreakReq{}); !r.IsOk() || r.Value().State != StateBreak {
		t.Fatalf("break failed: %+v", r)
	}
	// break again → not on shift (we're on break)
	assertFail(t, svc.Break(context.Background(), biz, user, BreakReq{}), CodeNotOnShift)

	if r := svc.Resume(context.Background(), biz, user); !r.IsOk() || r.Value().State != StateOn {
		t.Fatalf("resume failed: %+v", r)
	}
	if r := svc.End(context.Background(), biz, user, EndReq{}); !r.IsOk() || r.Value().State != StateOff {
		t.Fatalf("end failed: %+v", r)
	}
	// nothing live now → me.current is nil
	me := svc.Me(context.Background(), user)
	if !me.IsOk() || me.Value().Current != nil {
		t.Fatalf("expected no current shift after end: %+v", me.Value())
	}
}

// GAP 11: a break can carry a duration, surfaced on the view for the client countdown; a
// non-positive duration is rejected.
func TestBreak_WithMinutes(t *testing.T) {
	svc := NewService(newFake(), nil)
	biz, user, branch := uuid.New(), uuid.New(), uuid.New()
	b := branch.String()
	svc.Start(context.Background(), biz, user, StartReq{BranchID: &b})

	mins := int32(15)
	r := svc.Break(context.Background(), biz, user, BreakReq{Minutes: &mins})
	if !r.IsOk() || r.Value().BreakMinutes == nil || *r.Value().BreakMinutes != 15 {
		t.Fatalf("break minutes not carried: %+v", r.Value())
	}
	// resume clears the duration
	rr := svc.Resume(context.Background(), biz, user)
	if !rr.IsOk() || rr.Value().BreakMinutes != nil {
		t.Fatalf("resume should clear break minutes: %+v", rr.Value())
	}
	// a zero/negative duration is rejected
	svc.Break(context.Background(), biz, user, BreakReq{}) // back on break (no minutes)
	svc.Resume(context.Background(), biz, user)
	bad := int32(0)
	assertFail(t, svc.Break(context.Background(), biz, user, BreakReq{Minutes: &bad}), CodeValidation)
}

// GAP 8: ending a shift can record a hand-off colleague, surfaced on the view.
func TestEnd_WithHandover(t *testing.T) {
	svc := NewService(newFake(), nil)
	biz, user, branch := uuid.New(), uuid.New(), uuid.New()
	colleague := uuid.New().String()
	b := branch.String()
	svc.Start(context.Background(), biz, user, StartReq{BranchID: &b})

	r := svc.End(context.Background(), biz, user, EndReq{HandoverUserID: &colleague})
	if !r.IsOk() || r.Value().HandoverUserID == nil || *r.Value().HandoverUserID != colleague {
		t.Fatalf("handover not recorded: %+v", r.Value())
	}
}

// GAP 10: the roster lists everyone currently on shift at a branch.
func TestRoster_ListsActiveStaff(t *testing.T) {
	svc := NewService(newFake(), nil)
	biz, branch := uuid.New(), uuid.New()
	b := branch.String()
	u1, u2, u3 := uuid.New(), uuid.New(), uuid.New()
	svc.Start(context.Background(), biz, u1, StartReq{BranchID: &b})
	svc.Start(context.Background(), biz, u2, StartReq{BranchID: &b})
	// u3 starts then ends — must NOT appear
	svc.Start(context.Background(), biz, u3, StartReq{BranchID: &b})
	svc.End(context.Background(), biz, u3, EndReq{})

	r := svc.Roster(context.Background(), biz, branch)
	if !r.IsOk() || len(r.Value()) != 2 {
		t.Fatalf("roster should list the 2 active staff, got %d", len(r.Value()))
	}
}

func TestResume_NotOnBreak(t *testing.T) {
	svc := NewService(newFake(), nil)
	biz, user, branch := uuid.New(), uuid.New(), uuid.New()
	b := branch.String()
	svc.Start(context.Background(), biz, user, StartReq{BranchID: &b})
	assertFail(t, svc.Resume(context.Background(), biz, user), CodeNotOnBreak)
}

func TestMe_ShowsCurrentAndNext(t *testing.T) {
	repo := newFake()
	svc := NewService(repo, nil)
	biz, user, branch := uuid.New(), uuid.New(), uuid.New()
	b := branch.String()
	svc.Start(context.Background(), biz, user, StartReq{BranchID: &b})
	// a future scheduled shift
	svc.Schedule(context.Background(), biz, ScheduleReq{UserID: user.String(), BranchID: branch.String()})
	me := svc.Me(context.Background(), user)
	if !me.IsOk() || me.Value().Current == nil {
		t.Fatalf("expected a current shift: %+v", me.Value())
	}
	if me.Value().Next == nil {
		t.Fatalf("expected a next scheduled shift")
	}
}

func TestDeleteSchedule_OnlyScheduled(t *testing.T) {
	repo := newFake()
	svc := NewService(repo, nil)
	biz, user, branch := uuid.New(), uuid.New(), uuid.New()
	b := branch.String()
	started := svc.Start(context.Background(), biz, user, StartReq{BranchID: &b})
	id := started.Value().ID
	sid, _ := uuid.Parse(id)
	assertFail(t, svc.DeleteSchedule(context.Background(), biz, sid), CodeNotScheduled)
}

// ---- Tenant isolation (sprint 022 stage 0, F-009 / F-010) ----

func TestSchedule_ForeignUserIsRefused(t *testing.T) {
	repo := newFake()
	svc := NewService(repo, nil)
	me, other := uuid.New(), uuid.New()
	foreignUser, branch := uuid.New(), uuid.New()
	repo.userBiz[foreignUser] = other // belongs to another restaurant
	repo.branchBiz[branch] = me
	res := svc.Schedule(context.Background(), me, ScheduleReq{UserID: foreignUser.String(), BranchID: branch.String()})
	assertFail(t, res, codes.Forbidden)
	if len(repo.shifts) != 0 {
		t.Fatalf("a shift for another tenant's user must not be written")
	}
}

func TestSchedule_ForeignBranchIsRefused(t *testing.T) {
	repo := newFake()
	svc := NewService(repo, nil)
	me, other := uuid.New(), uuid.New()
	user, foreignBranch := uuid.New(), uuid.New()
	repo.userBiz[user] = me
	repo.branchBiz[foreignBranch] = other
	res := svc.Schedule(context.Background(), me, ScheduleReq{UserID: user.String(), BranchID: foreignBranch.String()})
	assertFail(t, res, codes.Forbidden)
	if len(repo.shifts) != 0 {
		t.Fatalf("a shift on another tenant's branch must not be written")
	}
}

func TestListSchedule_OtherTenantSeesNothing(t *testing.T) {
	repo := newFake()
	svc := NewService(repo, nil)
	owner, intruder := uuid.New(), uuid.New()
	user, branch := uuid.New(), uuid.New()
	repo.userBiz[user], repo.branchBiz[branch] = owner, owner
	start := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	end := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	if r := svc.Schedule(context.Background(), owner, ScheduleReq{UserID: user.String(), BranchID: branch.String(), ScheduledStart: &start, ScheduledEnd: &end}); !r.IsOk() {
		t.Fatalf("setup schedule failed: %+v", r)
	}
	// the owner sees it
	if got := svc.ListSchedule(context.Background(), owner, branch, "", ""); !got.IsOk() || len(got.Value()) != 1 {
		t.Fatalf("owner should see 1 scheduled shift, got %+v", got)
	}
	// another business asking with the same branch id sees nothing
	got := svc.ListSchedule(context.Background(), intruder, branch, "", "")
	if !got.IsOk() || len(got.Value()) != 0 {
		t.Fatalf("another tenant must see no shifts for this branch, got %+v", got)
	}
}

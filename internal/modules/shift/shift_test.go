package shift

import (
	"context"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// fakeRepo is an in-memory shift Repository. It models the one-live-shift-per-user invariant: a
// second StartAdhoc/StartScheduled while a live shift exists returns the unique-violation error.
type fakeRepo struct {
	shifts map[uuid.UUID]db.Shift
	unique bool // next write should report a unique violation
}

func newFake() *fakeRepo { return &fakeRepo{shifts: map[uuid.UUID]db.Shift{}} }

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
func (f *fakeRepo) ListScheduled(ctx context.Context, branch uuid.UUID, from, to *time.Time) ([]db.Shift, error) {
	out := []db.Shift{}
	for _, s := range f.shifts {
		if s.BranchID == branch && s.ScheduledStart != nil {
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
func (f *fakeRepo) Break(ctx context.Context, biz, id uuid.UUID, cover *uuid.UUID) (db.Shift, bool, error) {
	s, ok := f.shifts[id]
	if !ok || s.BusinessID != biz || s.State != StateOn {
		return db.Shift{}, false, nil
	}
	now := time.Now().UTC()
	s.State, s.BreakStartedAt = StateBreak, &now
	f.shifts[id] = s
	return s, true, nil
}
func (f *fakeRepo) Resume(ctx context.Context, biz, id uuid.UUID) (db.Shift, bool, error) {
	s, ok := f.shifts[id]
	if !ok || s.BusinessID != biz || s.State != StateBreak {
		return db.Shift{}, false, nil
	}
	s.State, s.BreakStartedAt = StateOn, nil
	f.shifts[id] = s
	return s, true, nil
}
func (f *fakeRepo) End(ctx context.Context, biz, id uuid.UUID) (db.Shift, bool, error) {
	s, ok := f.shifts[id]
	if !ok || s.BusinessID != biz || (s.State != StateOn && s.State != StateBreak) {
		return db.Shift{}, false, nil
	}
	now := time.Now().UTC()
	s.State, s.EndsAt = StateOff, &now
	f.shifts[id] = s
	return s, true, nil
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
	if r := svc.End(context.Background(), biz, user); !r.IsOk() || r.Value().State != StateOff {
		t.Fatalf("end failed: %+v", r)
	}
	// nothing live now → me.current is nil
	me := svc.Me(context.Background(), user)
	if !me.IsOk() || me.Value().Current != nil {
		t.Fatalf("expected no current shift after end: %+v", me.Value())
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

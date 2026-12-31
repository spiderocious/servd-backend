package call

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

// fakeRepo is an in-memory call Repository. Tx runs inline; Enqueue records events.
type fakeRepo struct {
	calls     map[uuid.UUID]db.Call
	lastGuest map[uuid.UUID]uuid.UUID // tableID -> callID
	passes    map[uuid.UUID]int
	reasons   map[uuid.UUID]string
	events    []string
	onShift   int // on-shift staff who haven't passed (A-04)
}

func newFake() *fakeRepo {
	return &fakeRepo{
		calls: map[uuid.UUID]db.Call{}, lastGuest: map[uuid.UUID]uuid.UUID{},
		passes: map[uuid.UUID]int{}, reasons: map[uuid.UUID]string{},
	}
}

func (f *fakeRepo) Tx(ctx context.Context, fn func(Repository) error) error { return fn(f) }
func (f *fakeRepo) Enqueue(ctx context.Context, kind string, _, _ *uuid.UUID, _ any) error {
	f.events = append(f.events, kind)
	return nil
}

func (f *fakeRepo) CreateCall(ctx context.Context, p db.CreateCallParams) (db.Call, error) {
	c := db.Call{
		ID: uuid.New(), BusinessID: p.BusinessID, BranchID: p.BranchID, TableID: p.TableID, AreaID: p.AreaID,
		Status: StatusWaiting, ReasonID: p.ReasonID, Note: p.Note, Source: p.Source,
		EstimateSeconds: p.EstimateSeconds, LinkedOrderID: p.LinkedOrderID, CreatedAt: time.Now().UTC(),
	}
	f.calls[c.ID] = c
	if p.Source == SourceGuest && p.TableID.Valid {
		f.lastGuest[uuid.UUID(p.TableID.Bytes)] = c.ID
	}
	return c, nil
}

func (f *fakeRepo) GetCall(ctx context.Context, biz, id uuid.UUID) (db.Call, bool, error) {
	c, ok := f.calls[id]
	if !ok || c.BusinessID != biz {
		return db.Call{}, false, nil
	}
	return c, true, nil
}
func (f *fakeRepo) GetCallPublic(ctx context.Context, id uuid.UUID) (db.Call, bool, error) {
	c, ok := f.calls[id]
	return c, ok, nil
}
func (f *fakeRepo) LastGuestCallForTable(ctx context.Context, tableID uuid.UUID) (db.Call, bool, error) {
	id, ok := f.lastGuest[tableID]
	if !ok {
		return db.Call{}, false, nil
	}
	return f.calls[id], true, nil
}
func (f *fakeRepo) ListCallsForBranch(ctx context.Context, businessID, branchID uuid.UUID, status *string, _ *uuid.UUID, _ int32) ([]db.Call, error) {
	out := []db.Call{}
	for _, c := range f.calls {
		if c.BusinessID != businessID || c.BranchID != branchID {
			continue
		}
		if status != nil && c.Status != *status {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}
func (f *fakeRepo) AcceptCall(ctx context.Context, biz, id, by uuid.UUID) (db.Call, bool, error) {
	c, ok := f.calls[id]
	if !ok || c.BusinessID != biz || c.Status != StatusWaiting {
		return db.Call{}, false, nil
	}
	now := time.Now().UTC()
	c.Status = StatusAccepted
	c.AcceptedBy = pgtype.UUID{Bytes: by, Valid: true}
	c.AcceptedAt = &now
	f.calls[id] = c
	return c, true, nil
}
func (f *fakeRepo) PassCall(ctx context.Context, biz, id uuid.UUID) (db.Call, bool, error) {
	c, ok := f.calls[id]
	if !ok || c.BusinessID != biz || (c.Status != StatusWaiting && c.Status != StatusAccepted) {
		return db.Call{}, false, nil
	}
	c.Status = StatusWaiting
	c.AcceptedBy = pgtype.UUID{}
	c.AcceptedAt = nil
	f.calls[id] = c
	return c, true, nil
}
func (f *fakeRepo) DoneCall(ctx context.Context, biz, id uuid.UUID) (db.Call, bool, error) {
	c, ok := f.calls[id]
	if !ok || c.BusinessID != biz || c.Status != StatusAccepted {
		return db.Call{}, false, nil
	}
	now := time.Now().UTC()
	c.Status = StatusDone
	c.DoneAt = &now
	f.calls[id] = c
	return c, true, nil
}
func (f *fakeRepo) CancelCall(ctx context.Context, biz, id uuid.UUID) (db.Call, bool, error) {
	c, ok := f.calls[id]
	if !ok || c.BusinessID != biz || (c.Status != StatusWaiting && c.Status != StatusAccepted) {
		return db.Call{}, false, nil
	}
	now := time.Now().UTC()
	c.Status = StatusCancelled
	c.CancelledAt = &now
	f.calls[id] = c
	return c, true, nil
}
func (f *fakeRepo) CancelCallPublic(ctx context.Context, id uuid.UUID) (db.Call, bool, error) {
	c, ok := f.calls[id]
	if !ok || c.Status != StatusWaiting || c.Source != SourceGuest {
		return db.Call{}, false, nil
	}
	now := time.Now().UTC()
	c.Status = StatusCancelled
	c.CancelledAt = &now
	f.calls[id] = c
	return c, true, nil
}
func (f *fakeRepo) RecordPass(ctx context.Context, callID, staffID uuid.UUID, reason *string) error {
	f.passes[callID]++
	return nil
}
func (f *fakeRepo) CountShiftStaffNotPassed(ctx context.Context, _, _, _ uuid.UUID) (int, error) {
	return f.onShift, nil
}
func (f *fakeRepo) GuestDetails(ctx context.Context, c db.Call) (string, string, string) {
	return "", "", ""
}
func (f *fakeRepo) ReasonLabel(ctx context.Context, reasonID uuid.UUID) (string, bool, error) {
	l, ok := f.reasons[reasonID]
	return l, ok, nil
}

type fakeTokens struct {
	scope GuestScope
	ok    bool
}

func (t fakeTokens) Resolve(_ context.Context, _ string) (GuestScope, bool) { return t.scope, t.ok }

func build(t *testing.T) (*service, *fakeRepo, GuestScope) {
	t.Helper()
	repo := newFake()
	scope := GuestScope{BusinessID: uuid.New(), BranchID: uuid.New(), TableID: uuid.New()}
	area := uuid.New()
	scope.AreaID = &area
	svc := NewService(repo, fakeTokens{scope: scope, ok: true}, nil)
	return svc, repo, scope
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

func TestCreateGuestCall_EmitsAndRoutesByArea(t *testing.T) {
	svc, repo, scope := build(t)
	res := svc.CreateGuestCall(context.Background(), "QR", CreateCallReq{})
	if !res.IsOk() {
		t.Fatalf("create failed: %s", res.Failure().Code.Identity)
	}
	if res.Value().Status != StatusWaiting {
		t.Fatalf("status=%s want waiting", res.Value().Status)
	}
	// one waiting call for the table, and a call.created event fired.
	if _, found, _ := repo.LastGuestCallForTable(context.Background(), scope.TableID); !found {
		t.Fatalf("no call recorded for table")
	}
	if len(repo.events) != 1 || repo.events[0] != EventCallCreated {
		t.Fatalf("events = %v, want [call.created]", repo.events)
	}
}

func TestCreateGuestCall_ThrottledWithinTwoMinutes(t *testing.T) {
	svc, _, _ := build(t)
	if r := svc.CreateGuestCall(context.Background(), "QR", CreateCallReq{}); !r.IsOk() {
		t.Fatalf("first call failed: %s", r.Failure().Code.Identity)
	}
	// immediate second call for the same table → throttled
	assertFail(t, svc.CreateGuestCall(context.Background(), "QR", CreateCallReq{}), CodeThrottled)
}

func TestCreateGuestCall_BadToken(t *testing.T) {
	svc := NewService(newFake(), fakeTokens{ok: false}, nil)
	assertFail(t, svc.CreateGuestCall(context.Background(), "x", CreateCallReq{}), CodeBadToken)
}

func TestCreateGuestCall_NoteTooLong(t *testing.T) {
	svc, _, _ := build(t)
	long := make([]byte, 141)
	for i := range long {
		long[i] = 'a'
	}
	s := string(long)
	assertFail(t, svc.CreateGuestCall(context.Background(), "QR", CreateCallReq{Note: &s}), CodeNoteTooLong)
}

func TestAccept_FirstWins(t *testing.T) {
	svc, repo, scope := build(t)
	created := svc.CreateGuestCall(context.Background(), "QR", CreateCallReq{})
	id, _ := uuid.Parse(created.Value().ID)
	w1, w2 := uuid.New(), uuid.New()

	first := svc.AcceptCall(context.Background(), scope.BusinessID, w1, id)
	if !first.IsOk() || first.Value().Status != StatusAccepted {
		t.Fatalf("first accept failed: %+v", first)
	}
	// second accept loses
	assertFail(t, svc.AcceptCall(context.Background(), scope.BusinessID, w2, id), CodeAlreadyTaken)
	_ = repo
}

func TestPass_ReturnsToPoolAndRecords(t *testing.T) {
	svc, repo, scope := build(t)
	created := svc.CreateGuestCall(context.Background(), "QR", CreateCallReq{})
	id, _ := uuid.Parse(created.Value().ID)
	w := uuid.New()
	svc.AcceptCall(context.Background(), scope.BusinessID, w, id)

	res := svc.PassCall(context.Background(), scope.BusinessID, w, id, nil)
	if !res.IsOk() || res.Value().Status != StatusWaiting {
		t.Fatalf("pass failed: %+v", res)
	}
	if repo.passes[id] != 1 {
		t.Fatalf("pass not recorded: %d", repo.passes[id])
	}
}

func TestPass_NobodyLeftEmitsUnattended(t *testing.T) {
	svc, repo, scope := build(t)
	created := svc.CreateGuestCall(context.Background(), "QR", CreateCallReq{})
	id, _ := uuid.Parse(created.Value().ID)
	w := uuid.New()

	repo.onShift = 1 // someone else can still take it
	svc.PassCall(context.Background(), scope.BusinessID, w, id, nil)
	for _, e := range repo.events {
		if e == EventCallUnattended {
			t.Fatalf("unattended emitted while another waiter is still available")
		}
	}

	repo.onShift = 0 // everyone on shift has passed
	svc.PassCall(context.Background(), scope.BusinessID, w, id, nil)
	found := false
	for _, e := range repo.events {
		found = found || e == EventCallUnattended
	}
	if !found {
		t.Fatalf("expected %s once nobody is left", EventCallUnattended)
	}
}

func TestDone_OnlyFromAccepted_SetsResponseTime(t *testing.T) {
	svc, _, scope := build(t)
	created := svc.CreateGuestCall(context.Background(), "QR", CreateCallReq{})
	id, _ := uuid.Parse(created.Value().ID)

	// done before accept → not accepted
	assertFail(t, svc.DoneCall(context.Background(), scope.BusinessID, id), CodeNotAccepted)

	svc.AcceptCall(context.Background(), scope.BusinessID, uuid.New(), id)
	res := svc.DoneCall(context.Background(), scope.BusinessID, id)
	if !res.IsOk() || res.Value().Status != StatusDone {
		t.Fatalf("done failed: %+v", res)
	}
	if res.Value().ResponseSeconds == nil {
		t.Fatalf("response time not computed")
	}

	// N-01: done on an ALREADY-done call is already_closed (not the less-precise not_accepted).
	assertFail(t, svc.DoneCall(context.Background(), scope.BusinessID, id), CodeAlreadyClosed)
}

func TestCancelGuest_OnlyWaiting(t *testing.T) {
	svc, _, scope := build(t)
	created := svc.CreateGuestCall(context.Background(), "QR", CreateCallReq{})
	id, _ := uuid.Parse(created.Value().ID)
	// accept it, then guest cancel should fail (not waiting)
	svc.AcceptCall(context.Background(), scope.BusinessID, uuid.New(), id)
	assertFail(t, svc.CancelGuestCall(context.Background(), id), CodeAlreadyClosed)
}

func TestKitchenCall_NoThrottle(t *testing.T) {
	svc, _, scope := build(t)
	a := scope.TableID
	// two kitchen calls back-to-back for the same table are both fine (no throttle).
	r1 := svc.CreateKitchenCall(context.Background(), scope.BusinessID, scope.BranchID, &a, scope.AreaID, nil, nil)
	r2 := svc.CreateKitchenCall(context.Background(), scope.BusinessID, scope.BranchID, &a, scope.AreaID, nil, nil)
	if !r1.IsOk() || !r2.IsOk() {
		t.Fatalf("kitchen calls should both succeed: %v %v", r1.IsOk(), r2.IsOk())
	}
	if r1.Value().Source != SourceKitchen {
		t.Fatalf("source=%s want kitchen", r1.Value().Source)
	}
}

func TestStaffCall_SourceStaffNoThrottle(t *testing.T) {
	svc, _, scope := build(t)
	a := scope.TableID
	// two staff "call for help" back-to-back for the same table both succeed (no guest throttle).
	r1 := svc.CreateStaffCall(context.Background(), scope.BusinessID, scope.BranchID, &a, scope.AreaID, nil)
	r2 := svc.CreateStaffCall(context.Background(), scope.BusinessID, scope.BranchID, &a, scope.AreaID, nil)
	if !r1.IsOk() || !r2.IsOk() {
		t.Fatalf("staff calls should both succeed: %v %v", r1.IsOk(), r2.IsOk())
	}
	if r1.Value().Source != SourceStaff {
		t.Fatalf("source=%s want staff", r1.Value().Source)
	}
	if r1.Value().Status != StatusWaiting {
		t.Fatalf("a new staff call should be waiting, got %s", r1.Value().Status)
	}
}

func TestStaffCall_WithoutTable(t *testing.T) {
	svc, _, scope := build(t)
	// a waiter asking for a hand not tied to a table — table/area nil is allowed.
	r := svc.CreateStaffCall(context.Background(), scope.BusinessID, scope.BranchID, nil, nil, nil)
	if !r.IsOk() {
		t.Fatalf("staff call without a table should succeed: %+v", r)
	}
	if r.Value().TableID != nil {
		t.Fatalf("expected no table on a floor-wide help call, got %v", *r.Value().TableID)
	}
}

func TestTakingLonger_DerivedFromEstimate(t *testing.T) {
	c := db.Call{Status: StatusWaiting, EstimateSeconds: 1, CreatedAt: time.Now().Add(-5 * time.Second)}
	if !takingLonger(c) {
		t.Fatalf("expected takingLonger true for an overdue waiting call")
	}
	c.Status = StatusAccepted
	if takingLonger(c) {
		t.Fatalf("accepted calls are never takingLonger")
	}
}

func TestFirstName(t *testing.T) {
	for in, want := range map[string]string{"Tunde Bakare": "Tunde", "Tunde": "Tunde", "": "", "Ada Obi Nwosu": "Ada"} {
		if got := firstName(in); got != want {
			t.Errorf("firstName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Sprint 022 stage 0 (F-024): the call board is tenant-scoped. A waiter from another restaurant who
// knows a branch id must see nothing.
func TestListCalls_OtherTenantSeesNothing(t *testing.T) {
	repo := newFake()
	svc := NewService(repo, fakeTokens{ok: false}, nil)
	owner, intruder, branch := uuid.New(), uuid.New(), uuid.New()
	id := uuid.New()
	repo.calls[id] = db.Call{ID: id, BusinessID: owner, BranchID: branch, Status: StatusWaiting}

	own := svc.ListCalls(context.Background(), owner, branch, uuid.New(), "")
	if !own.IsOk() || len(own.Value()) != 1 {
		t.Fatalf("owner should see its 1 call, got %+v", own)
	}
	foreign := svc.ListCalls(context.Background(), intruder, branch, uuid.New(), "")
	if !foreign.IsOk() || len(foreign.Value()) != 0 {
		t.Fatalf("another tenant must see no calls for this branch, got %+v", foreign)
	}
}

func (f *fakeRepo) ReasonVisible(ctx context.Context, businessID, reasonID uuid.UUID) (bool, error) {
	return true, nil
}

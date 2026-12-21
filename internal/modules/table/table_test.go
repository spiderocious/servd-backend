package table

import (
	"context"
	"strings"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// ============================ in-memory fake repo ============================

type fakeRepo struct {
	tables     map[uuid.UUID]db.Table
	tokens     map[uuid.UUID]db.TableToken // active token by table
	byToken    map[string]db.TableToken
	groups     map[uuid.UUID][]uuid.UUID // table -> assigned menu groups
	scans      map[uuid.UUID]int
	nextScanTS time.Time
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		tables: map[uuid.UUID]db.Table{}, tokens: map[uuid.UUID]db.TableToken{},
		byToken: map[string]db.TableToken{}, groups: map[uuid.UUID][]uuid.UUID{}, scans: map[uuid.UUID]int{},
	}
}

func (f *fakeRepo) Create(ctx context.Context, p db.CreateTableParams) (db.Table, error) {
	t := db.Table{ID: uuid.New(), BusinessID: p.BusinessID, BranchID: p.BranchID, AreaID: p.AreaID,
		Label: p.Label, Seats: p.Seats, Tag: p.Tag, Note: p.Note, Status: StatusActive, CreatedAt: time.Now()}
	f.tables[t.ID] = t
	return t, nil
}
func (f *fakeRepo) Get(ctx context.Context, businessID, id uuid.UUID) (db.Table, bool, error) {
	t, ok := f.tables[id]
	if !ok || t.BusinessID != businessID {
		return db.Table{}, false, nil
	}
	return t, true, nil
}
func (f *fakeRepo) ListForBusiness(ctx context.Context, businessID uuid.UUID, flt TableListFilter) ([]db.Table, error) {
	var out []db.Table
	for _, t := range f.tables {
		if t.BusinessID != businessID {
			continue
		}
		if flt.Status != nil && t.Status != *flt.Status {
			continue
		}
		if flt.AreaID != nil && !(t.AreaID.Valid && t.AreaID.Bytes == *flt.AreaID) {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}
func (f *fakeRepo) ListForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.Table, error) {
	var out []db.Table
	for _, t := range f.tables {
		if t.BusinessID == businessID && t.BranchID == branchID {
			out = append(out, t)
		}
	}
	return out, nil
}
func (f *fakeRepo) Update(ctx context.Context, p db.UpdateTableParams) (db.Table, error) {
	t := f.tables[p.ID]
	t.Label, t.Seats, t.AreaID, t.Tag, t.Note = p.Label, p.Seats, p.AreaID, p.Tag, p.Note
	f.tables[p.ID] = t
	return t, nil
}
func (f *fakeRepo) SetStatus(ctx context.Context, businessID, id uuid.UUID, status string) error {
	t := f.tables[id]
	t.Status = status
	f.tables[id] = t
	return nil
}
func (f *fakeRepo) Delete(ctx context.Context, businessID, id uuid.UUID) error {
	delete(f.tables, id)
	return nil
}
func (f *fakeRepo) CreateToken(ctx context.Context, token string, tableID, branchID, businessID uuid.UUID) error {
	tok := db.TableToken{Token: token, TableID: tableID, BranchID: branchID, BusinessID: businessID, Active: true}
	f.tokens[tableID] = tok
	f.byToken[token] = tok
	return nil
}
func (f *fakeRepo) GetActiveToken(ctx context.Context, tableID uuid.UUID) (db.TableToken, bool, error) {
	tok, ok := f.tokens[tableID]
	return tok, ok, nil
}
func (f *fakeRepo) DeactivateTokens(ctx context.Context, tableID uuid.UUID) error {
	delete(f.tokens, tableID)
	return nil
}
func (f *fakeRepo) ResolveToken(ctx context.Context, token string) (db.TableToken, bool, error) {
	tok, ok := f.byToken[token]
	if !ok || !tok.Active {
		return db.TableToken{}, false, nil
	}
	return tok, true, nil
}
func (f *fakeRepo) ClearMenuGroups(ctx context.Context, tableID uuid.UUID) error {
	delete(f.groups, tableID)
	return nil
}
func (f *fakeRepo) AssignMenuGroup(ctx context.Context, menuGroupID, tableID uuid.UUID) error {
	f.groups[tableID] = append(f.groups[tableID], menuGroupID)
	return nil
}
func (f *fakeRepo) ListMenuGroups(ctx context.Context, tableID uuid.UUID) ([]uuid.UUID, error) {
	return f.groups[tableID], nil
}
func (f *fakeRepo) RecordScan(ctx context.Context, businessID, branchID, tableID uuid.UUID, uaClass string) error {
	f.scans[tableID]++
	return nil
}
func (f *fakeRepo) CountScansSince(ctx context.Context, tableID uuid.UUID, since time.Time) (int64, error) {
	return int64(f.scans[tableID]), nil
}
func (f *fakeRepo) CountBusinessScansSince(ctx context.Context, businessID uuid.UUID, since time.Time) (int64, error) {
	n := 0
	for _, c := range f.scans {
		n += c
	}
	return int64(n), nil
}

// ============================ helpers ============================

func newSvc(f *fakeRepo) *service { return NewService(f, "https://getservd.io") }

func assertOk[T any](t *testing.T, r httpx.ServiceResult[T], want codes.Code) {
	t.Helper()
	if !r.IsOk() {
		t.Fatalf("expected ok %s, got failure %s", want.Identity, r.Failure().Code.Identity)
	}
	if got := r.SuccessCode().Identity; got != want.Identity {
		t.Fatalf("code = %s, want %s", got, want.Identity)
	}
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

func (f *fakeRepo) seedTable(businessID, branchID uuid.UUID, status string) db.Table {
	t := db.Table{ID: uuid.New(), BusinessID: businessID, BranchID: branchID, Label: "T1", Seats: 2,
		Status: status, CreatedAt: time.Now()}
	f.tables[t.ID] = t
	return t
}

// ============================ tests ============================

func TestCreateTable(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	f := newFakeRepo()
	svc := newSvc(f)

	res := svc.Create(ctx, biz, CreateTableReq{BranchID: branch.String(), Label: "Patio 4", Seats: 4})
	assertOk(t, res, CodeTableCreated)
	// a token was minted
	id := uuid.MustParse(res.Value().ID)
	if _, has, _ := f.GetActiveToken(ctx, id); !has {
		t.Fatal("expected a QR token minted on create")
	}

	// missing label → 422
	assertFail(t, svc.Create(ctx, biz, CreateTableReq{BranchID: branch.String(), Label: ""}), CodeValidation)
	// bad branch → 422
	assertFail(t, svc.Create(ctx, biz, CreateTableReq{BranchID: "nope", Label: "T2"}), CodeValidation)
}

// TestTableTagAndNote is the FLAG-12 regression: tag + note are optional, persist on create, and
// on update follow the nil=unchanged / present=overwrite (incl. clear) convention.
func TestTableTagAndNote(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	f := newFakeRepo()
	svc := newSvc(f)
	tag, note := "T1", "Window seat"

	res := svc.Create(ctx, biz, CreateTableReq{BranchID: branch.String(), Label: "Table 8", Seats: 2, Tag: &tag, Note: &note})
	assertOk(t, res, CodeTableCreated)
	if res.Value().Tag == nil || *res.Value().Tag != "T1" || res.Value().Note == nil || *res.Value().Note != "Window seat" {
		t.Fatalf("create should persist tag/note, got tag=%v note=%v", res.Value().Tag, res.Value().Note)
	}
	id := uuid.MustParse(res.Value().ID)

	// update with tag=nil, note=nil → both unchanged
	upd := svc.Update(ctx, biz, id, UpdateTableReq{Label: "Table 8", Seats: 4})
	assertOk(t, upd, CodeTableUpdated)
	if upd.Value().Tag == nil || *upd.Value().Tag != "T1" {
		t.Fatalf("nil tag on update must leave it unchanged, got %v", upd.Value().Tag)
	}

	// clear the note with "" but change the tag
	empty, newTag := "", "P4"
	upd2 := svc.Update(ctx, biz, id, UpdateTableReq{Label: "Table 8", Seats: 4, Tag: &newTag, Note: &empty})
	assertOk(t, upd2, CodeTableUpdated)
	if upd2.Value().Tag == nil || *upd2.Value().Tag != "P4" {
		t.Fatalf("tag should update to P4, got %v", upd2.Value().Tag)
	}
	if upd2.Value().Note != nil {
		t.Fatalf(`note cleared with "" should serialize as null, got %v`, *upd2.Value().Note)
	}
}

func TestPauseResume(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	f := newFakeRepo()
	svc := newSvc(f)
	tbl := f.seedTable(biz, branch, StatusActive)

	assertOk(t, svc.Pause(ctx, biz, tbl.ID), CodeTablePaused)
	assertFail(t, svc.Pause(ctx, biz, tbl.ID), CodeAlreadyPaused)
	assertOk(t, svc.Resume(ctx, biz, tbl.ID), CodeTableResumed)
	assertFail(t, svc.Resume(ctx, biz, tbl.ID), CodeAlreadyActive)

	// cross-tenant / unknown → not found
	assertFail(t, svc.Pause(ctx, uuid.New(), tbl.ID), CodeTableNotFound)
}

func TestQR(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	f := newFakeRepo()
	svc := newSvc(f)
	tbl := f.seedTable(biz, branch, StatusActive)

	res := svc.QR(ctx, biz, tbl.ID)
	assertOk(t, res, CodeQR)
	if res.Value().Token == "" || res.Value().URL == "" {
		t.Fatal("QR must carry a token + url")
	}
	if got := res.Value().URL; got[:len("https://getservd.io/m/")] != "https://getservd.io/m/" {
		t.Fatalf("QR url = %s, want <base>/m/<code>", got)
	}
	// the minted code carries no `t_` prefix and is the short length
	if tok := res.Value().Token; strings.HasPrefix(tok, "t_") || len(tok) != tokenLen {
		t.Fatalf("minted code = %q, want %d chars with no t_ prefix", tok, tokenLen)
	}
	// a second QR read returns the same (already-minted) token
	res2 := svc.QR(ctx, biz, tbl.ID)
	if res2.Value().Token != res.Value().Token {
		t.Fatal("QR token should be stable across reads")
	}
}

func TestSetMenuGroups(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	f := newFakeRepo()
	svc := newSvc(f)
	tbl := f.seedTable(biz, branch, StatusActive)

	g1, g2 := uuid.New(), uuid.New()
	res := svc.SetMenuGroups(ctx, biz, tbl.ID, SetMenuGroupsReq{MenuGroupIDs: []string{g1.String(), g2.String()}})
	assertOk(t, res, CodeMenuGroupsSet)
	if len(f.groups[tbl.ID]) != 2 {
		t.Fatalf("assigned groups = %d, want 2", len(f.groups[tbl.ID]))
	}

	// FLAG-13: GET /owner/tables/:id round-trips the selection so the owner's editor can pre-fill.
	got := svc.Get(ctx, biz, tbl.ID)
	assertOk(t, got, CodeTableDetail)
	if ids := got.Value().MenuGroupIDs; len(ids) != 2 || ids[0] != g1.String() || ids[1] != g2.String() {
		t.Fatalf("detail MenuGroupIDs = %v, want [%s %s]", ids, g1, g2)
	}

	// an invalid id in the list → 422, and the clear+reassign is not applied past the bad id
	assertFail(t, svc.SetMenuGroups(ctx, biz, tbl.ID, SetMenuGroupsReq{MenuGroupIDs: []string{"bad"}}), CodeValidation)
}

// TestGetTableMenuGroupsEmpty: a table with no assignment returns an empty (non-nil) list on GET,
// never null, so the FLAG-13 editor can bind it directly.
func TestGetTableMenuGroupsEmpty(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	f := newFakeRepo()
	svc := newSvc(f)
	tbl := f.seedTable(biz, branch, StatusActive)

	got := svc.Get(ctx, biz, tbl.ID)
	assertOk(t, got, CodeTableDetail)
	if got.Value().MenuGroupIDs == nil {
		t.Fatalf("MenuGroupIDs should be [] not nil on GET")
	}
	if len(got.Value().MenuGroupIDs) != 0 {
		t.Fatalf("expected no groups, got %v", got.Value().MenuGroupIDs)
	}
}

func TestRecordScanAndCount(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	f := newFakeRepo()
	svc := newSvc(f)
	tbl := f.seedTable(biz, branch, StatusActive)
	_ = f.CreateToken(ctx, "t_abc", tbl.ID, branch, biz)

	// a scan on a known token records
	assertOk(t, svc.RecordScan(ctx, "t_abc", "Mozilla/5.0 (iPhone)"), CodeScanRecorded)
	// an unknown token is a silent no-op success (no leak)
	assertOk(t, svc.RecordScan(ctx, "t_unknown", "x"), CodeScanRecorded)

	cnt := svc.ScansToday(ctx, biz, tbl.ID)
	assertOk(t, cnt, CodeScanCount)
	if cnt.Value().Count != 1 {
		t.Fatalf("scans today = %d, want 1", cnt.Value().Count)
	}
}

func TestUaClass(t *testing.T) {
	cases := map[string]string{
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0)": uaIOS,
		"Mozilla/5.0 (Linux; Android 14)":          uaAndroid,
		"curl/8.0":                                  uaOther,
	}
	for ua, want := range cases {
		if got := uaClass(ua); got != want {
			t.Fatalf("uaClass(%q) = %s, want %s", ua, got, want)
		}
	}
}

func TestDelete(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	f := newFakeRepo()
	svc := newSvc(f)
	tbl := f.seedTable(biz, branch, StatusActive)
	_ = f.CreateToken(ctx, "t_del", tbl.ID, branch, biz)

	assertOk(t, svc.Delete(ctx, biz, tbl.ID), CodeTableDeleted)
	if _, ok := f.tables[tbl.ID]; ok {
		t.Fatal("table not deleted")
	}
	assertFail(t, svc.Delete(ctx, biz, tbl.ID), CodeTableNotFound)
}

func TestUpdateKeepsUnsetFields(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	f := newFakeRepo()
	svc := newSvc(f)
	tbl := f.seedTable(biz, branch, StatusActive)

	// update only the label; seats should be kept from current
	res := svc.Update(ctx, biz, tbl.ID, UpdateTableReq{Label: "Window 2"})
	assertOk(t, res, CodeTableUpdated)
	if res.Value().Label != "Window 2" || res.Value().Seats != 2 {
		t.Fatalf("after update label=%s seats=%d want Window 2/2", res.Value().Label, res.Value().Seats)
	}
}

// fakeOccupancy is a scripted OccupancyLookup for the owner-list overlay test.
type fakeOccupancy struct{ m map[uuid.UUID]Occupancy }

func (f fakeOccupancy) OpenSessionsForBusiness(ctx context.Context, businessID uuid.UUID) (map[uuid.UUID]Occupancy, error) {
	return f.m, nil
}

func TestList_OverlaysOccupancyWhenWired(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	f := newFakeRepo()
	occupied := f.seedTable(biz, branch, StatusActive)
	free := f.seedTable(biz, branch, StatusActive)

	sessionID := uuid.New()
	seated := int32(2)
	svc := newSvc(f).WithOccupancy(fakeOccupancy{m: map[uuid.UUID]Occupancy{
		occupied.ID: {SessionID: sessionID, SeatedCount: &seated, OpenedAt: time.Now().UTC()},
	}})

	res := svc.List(ctx, biz, TableListFilter{})
	assertOk(t, res, CodeTableList)
	var sawOccupied, sawFree bool
	for _, v := range res.Value() {
		switch v.ID {
		case occupied.ID.String():
			sawOccupied = true
			if v.Occupancy == nil || v.Occupancy.SessionID != sessionID.String() {
				t.Fatalf("occupied table should carry its session: %+v", v.Occupancy)
			}
		case free.ID.String():
			sawFree = true
			if v.Occupancy != nil {
				t.Fatalf("free table must have null occupancy, got %+v", v.Occupancy)
			}
		}
	}
	if !sawOccupied || !sawFree {
		t.Fatal("both tables should be listed")
	}
}

func TestList_WithoutOccupancyLookup_OmitsOverlay(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	f := newFakeRepo()
	f.seedTable(biz, branch, StatusActive)
	// no WithOccupancy — the list still works, occupancy simply null everywhere.
	res := newSvc(f).List(ctx, biz, TableListFilter{})
	assertOk(t, res, CodeTableList)
	for _, v := range res.Value() {
		if v.Occupancy != nil {
			t.Fatalf("without a lookup, occupancy must be null, got %+v", v.Occupancy)
		}
	}
}

// note-2 #30: the owner tables list filters by status and area (backend-supported). An empty filter
// returns all; a status/area filter narrows; both together intersect.
func TestList_FiltersByStatusAndArea(t *testing.T) {
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.New()
	areaA, areaB := uuid.New(), uuid.New()
	f := newFakeRepo()
	pgArea := func(id uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: id, Valid: true} }
	add := func(status string, area uuid.UUID) uuid.UUID {
		tbl := db.Table{ID: uuid.New(), BusinessID: biz, BranchID: branch, Label: "T", Seats: 2,
			Status: status, AreaID: pgArea(area), CreatedAt: time.Now()}
		f.tables[tbl.ID] = tbl
		return tbl.ID
	}
	activeA := add(StatusActive, areaA)
	pausedA := add(StatusPaused, areaA)
	activeB := add(StatusActive, areaB)

	ids := func(res httpx.ServiceResult[[]TableView]) map[string]bool {
		m := map[string]bool{}
		for _, v := range res.Value() {
			m[v.ID] = true
		}
		return m
	}

	// No filter → all three.
	all := ids(newSvc(f).List(ctx, biz, TableListFilter{}))
	if len(all) != 3 {
		t.Fatalf("empty filter should return all 3 tables, got %d", len(all))
	}

	// Status only → just the two active.
	active := StatusActive
	gotActive := ids(newSvc(f).List(ctx, biz, TableListFilter{Status: &active}))
	if !gotActive[activeA.String()] || !gotActive[activeB.String()] || gotActive[pausedA.String()] || len(gotActive) != 2 {
		t.Fatalf("status=active should return the 2 active tables only, got %v", gotActive)
	}

	// Area only → the two in area A.
	gotAreaA := ids(newSvc(f).List(ctx, biz, TableListFilter{AreaID: &areaA}))
	if !gotAreaA[activeA.String()] || !gotAreaA[pausedA.String()] || gotAreaA[activeB.String()] || len(gotAreaA) != 2 {
		t.Fatalf("area=A should return the 2 area-A tables only, got %v", gotAreaA)
	}

	// Both → the intersection: active AND area A.
	gotBoth := ids(newSvc(f).List(ctx, biz, TableListFilter{Status: &active, AreaID: &areaA}))
	if !gotBoth[activeA.String()] || len(gotBoth) != 1 {
		t.Fatalf("status=active & area=A should return exactly activeA, got %v", gotBoth)
	}
}

func TestCodesDistinct(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range []codes.Code{
		CodeTableCreated, CodeTableList, CodeTableDetail, CodeTableUpdated, CodeTableDeleted,
		CodeTablePaused, CodeTableResumed, CodeMenuGroupsSet, CodeQR, CodeScanRecorded, CodeScanCount,
		CodeValidation, CodeTableNotFound, CodeAlreadyPaused, CodeAlreadyActive, CodePersist,
	} {
		if seen[c.Identity] {
			t.Fatalf("duplicate code identity %s", c.Identity)
		}
		seen[c.Identity] = true
	}
}

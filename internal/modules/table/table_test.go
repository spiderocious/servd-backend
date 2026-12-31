package table

import (
	"context"
	"fmt"
	"servd/backend/internal/platform/audit"
	"sort"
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
		Label: p.Label, Seats: p.Seats, Tag: p.Tag, Note: p.Note, Status: StatusActive, CreatedAt: time.Now(),
		Slug: p.Slug, QrStyle: p.QrStyle, RequireGuestName: p.RequireGuestName}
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
func (f *fakeRepo) matching(businessID uuid.UUID, flt TableListFilter) []db.Table {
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
		if flt.Search != nil && !strings.Contains(strings.ToLower(t.Label), strings.ToLower(*flt.Search)) {
			continue
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

func (f *fakeRepo) ListPage(ctx context.Context, businessID uuid.UUID, flt TableListFilter, limit, offset int32) ([]db.Table, int64, error) {
	all := f.matching(businessID, flt)
	lo, hi := int(offset), int(offset+limit)
	if lo > len(all) {
		lo = len(all)
	}
	if hi > len(all) {
		hi = len(all)
	}
	return all[lo:hi], int64(len(all)), nil
}

func (f *fakeRepo) ListIDsMatching(ctx context.Context, businessID uuid.UUID, flt TableListFilter, limit int32) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for _, t := range f.matching(businessID, flt) {
		if int32(len(out)) >= limit {
			break
		}
		out = append(out, t.ID)
	}
	return out, nil
}

func (f *fakeRepo) MenuGroupsForTables(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	out := map[uuid.UUID][]uuid.UUID{}
	for _, id := range ids {
		out[id] = f.groups[id]
	}
	return out, nil
}

func (f *fakeRepo) ScansTodayForTables(ctx context.Context, businessID uuid.UUID, ids []uuid.UUID, since time.Time) (map[uuid.UUID]int64, error) {
	out := map[uuid.UUID]int64{}
	for _, id := range ids {
		out[id] = int64(f.scans[id])
	}
	return out, nil
}

func (f *fakeRepo) AreaInBusiness(ctx context.Context, businessID, areaID uuid.UUID) (bool, error) {
	return true, nil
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
	if p.SetSlug {
		t.Slug = p.Slug
	}
	if p.QrStyle != nil {
		t.QrStyle = *p.QrStyle
	}
	if p.RequireGuestName != nil {
		t.RequireGuestName = *p.RequireGuestName
	}
	f.tables[p.ID] = t
	return t, nil
}
func (f *fakeRepo) SlugTaken(ctx context.Context, slug string, excludeID uuid.UUID) (bool, error) {
	for id, t := range f.tables {
		if id != excludeID && t.Slug != nil && strings.EqualFold(*t.Slug, slug) {
			return true, nil
		}
	}
	return false, nil
}
func (f *fakeRepo) TokenCodeTaken(ctx context.Context, token string) (bool, error) {
	_, ok := f.byToken[token]
	return ok, nil
}
func (f *fakeRepo) ResolveSlug(ctx context.Context, slug string) (db.ResolveTableSlugRow, bool, error) {
	for id, t := range f.tables {
		if t.Slug != nil && strings.EqualFold(*t.Slug, slug) {
			return db.ResolveTableSlugRow{ID: id, BusinessID: t.BusinessID, BranchID: t.BranchID}, true, nil
		}
	}
	return db.ResolveTableSlugRow{}, false, nil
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
func (f *fakeRepo) ActiveTokensForBusiness(ctx context.Context, businessID uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	for tid, tok := range f.tokens {
		if tok.BusinessID == businessID {
			out[tid] = tok.Token
		}
	}
	return out, nil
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
		"curl/8.0":                                 uaOther,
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
		CodeSlugChecked, CodeSlugTaken,
	} {
		if seen[c.Identity] {
			t.Fatalf("duplicate code identity %s", c.Identity)
		}
		seen[c.Identity] = true
	}
}

// ============================ note-2 #42: table link (slug), QR style, guest-name gate ============================

func sp(s string) *string { return &s }

func TestCreate_DefaultsQRStyleAndGuestName(t *testing.T) {
	f := newFakeRepo()
	res := newSvc(f).Create(context.Background(), uuid.New(), CreateTableReq{BranchID: uuid.NewString(), Label: "T1"})
	assertOk(t, res, CodeTableCreated)
	v := res.Value()
	if v.Slug != nil || v.RequireGuestName {
		t.Fatalf("a fresh table has no slug and no guest-name gate: %+v", v)
	}
	if v.QRStyle != DefaultQRStyle() {
		t.Fatalf("expected the default QR style, got %+v", v.QRStyle)
	}
}

func TestCreate_StoresSlugStyleAndGuestName(t *testing.T) {
	f := newFakeRepo()
	yes := true
	style := QRStyle{Colour: "#c0261c", Logo: false, Frame: FrameTent, Label: "Corner 4", CTA: "Scan to pay"}
	res := newSvc(f).Create(context.Background(), uuid.New(), CreateTableReq{
		BranchID: uuid.NewString(), Label: "T4", Slug: sp("  Pepper-Soup-T04 "), QRStyle: &style, RequireGuestName: &yes,
	})
	assertOk(t, res, CodeTableCreated)
	v := res.Value()
	if v.Slug == nil || *v.Slug != "pepper-soup-t04" {
		t.Fatalf("slug should be normalised to lowercase: %v", v.Slug)
	}
	if v.QRStyle.Colour != "#C0261C" || v.QRStyle.Frame != FrameTent || v.QRStyle.Logo || v.QRStyle.Label != "Corner 4" || v.QRStyle.CTA != "Scan to pay" {
		t.Fatalf("style not stored/normalised: %+v", v.QRStyle)
	}
	if !v.RequireGuestName {
		t.Fatal("the guest-name gate should be stored")
	}
}

func TestSlug_Validation(t *testing.T) {
	svc := newSvc(newFakeRepo())
	ctx := context.Background()
	for name, slug := range map[string]string{
		"too short": "ab", "uppercase symbols": "no spaces here", "leading hyphen": "-abc", "trailing hyphen": "abc-",
		"double hyphen": "ab--cd", "unicode": "café-bar", "too long": strings.Repeat("a", 41),
	} {
		r := svc.CheckSlug(ctx, slug, nil)
		assertOk(t, r, CodeSlugChecked)
		if r.Value().Available || r.Value().Reason != "invalid" {
			t.Errorf("%s (%q) should be invalid, got %+v", name, slug, r.Value())
		}
	}
	r := svc.CheckSlug(ctx, "Owner", nil)
	if r.Value().Available || r.Value().Reason != "reserved" {
		t.Errorf("reserved word must be rejected: %+v", r.Value())
	}
	ok := svc.CheckSlug(ctx, "peppersoup-t04", nil)
	if !ok.Value().Available || ok.Value().Reason != "" {
		t.Errorf("a clean slug should be available: %+v", ok.Value())
	}
	assertFail(t, svc.CheckSlug(ctx, "  ", nil), CodeValidation)
}

func TestSlug_TakenByAnotherTableButNotByItself(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	ctx := context.Background()
	biz, branch := uuid.New(), uuid.NewString()
	a := svc.Create(ctx, biz, CreateTableReq{BranchID: branch, Label: "A", Slug: sp("corner-table")}).Value()
	// another table (even another business — the slug is a shared public path) cannot take it
	assertFail(t, svc.Create(ctx, uuid.New(), CreateTableReq{BranchID: branch, Label: "B", Slug: sp("Corner-Table")}), CodeSlugTaken)
	chk := svc.CheckSlug(ctx, "corner-table", nil)
	if chk.Value().Available || chk.Value().Reason != "taken" {
		t.Fatalf("should report taken: %+v", chk.Value())
	}
	// ...but the owning table keeps it (exclude) and can re-save it
	id := uuid.MustParse(a.ID)
	if own := svc.CheckSlug(ctx, "corner-table", &id); !own.Value().Available {
		t.Fatalf("a table must be able to keep its own slug: %+v", own.Value())
	}
	assertOk(t, svc.Update(ctx, biz, id, UpdateTableReq{Slug: sp("corner-table")}), CodeTableUpdated)
}

func TestSlug_CannotShadowARealQRCode(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	ctx := context.Background()
	biz := uuid.New()
	tb := svc.Create(ctx, biz, CreateTableReq{BranchID: uuid.NewString(), Label: "T1"}).Value()
	qr := svc.QR(ctx, biz, uuid.MustParse(tb.ID)).Value()
	// QR codes are mixed-case; a slug is lowercase, so shadow only matters for an all-lowercase code.
	f.byToken["lowercasecode"] = db.TableToken{Token: "lowercasecode", Active: true}
	r := svc.CheckSlug(ctx, "lowercasecode", nil)
	if r.Value().Available || r.Value().Reason != "taken" {
		t.Fatalf("a slug equal to a real QR code must be rejected: %+v (token %s)", r.Value(), qr.Token)
	}
}

func TestUpdate_SetClearAndKeepSlug(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	ctx := context.Background()
	biz := uuid.New()
	id := uuid.MustParse(svc.Create(ctx, biz, CreateTableReq{BranchID: uuid.NewString(), Label: "T1", Slug: sp("first-link")}).Value().ID)

	// nil slug leaves it alone
	if v := svc.Update(ctx, biz, id, UpdateTableReq{Label: "T1b"}).Value(); v.Slug == nil || *v.Slug != "first-link" {
		t.Fatalf("an update that omits slug must keep it: %v", v.Slug)
	}
	// a new slug replaces it
	if v := svc.Update(ctx, biz, id, UpdateTableReq{Slug: sp("second-link")}).Value(); v.Slug == nil || *v.Slug != "second-link" {
		t.Fatalf("slug not replaced: %v", v.Slug)
	}
	// "" clears it
	if v := svc.Update(ctx, biz, id, UpdateTableReq{Slug: sp("")}).Value(); v.Slug != nil {
		t.Fatalf("an empty slug must clear it: %v", *v.Slug)
	}
	// invalid is rejected and nothing changes
	assertFail(t, svc.Update(ctx, biz, id, UpdateTableReq{Slug: sp("x")}), CodeValidation)
}

func TestUpdate_QRStyleAndGuestName(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	ctx := context.Background()
	biz := uuid.New()
	id := uuid.MustParse(svc.Create(ctx, biz, CreateTableReq{BranchID: uuid.NewString(), Label: "T1"}).Value().ID)
	yes := true
	v := svc.Update(ctx, biz, id, UpdateTableReq{QRStyle: &QRStyle{Colour: "#157F3D", Logo: true, Frame: FrameSticker, CTA: ""}, RequireGuestName: &yes}).Value()
	if v.QRStyle.Colour != "#157F3D" || v.QRStyle.Frame != FrameSticker || v.QRStyle.CTA != defaultQRCTA || !v.RequireGuestName {
		t.Fatalf("style/guest-name not applied (empty CTA falls back to the default): %+v", v)
	}
	// an update with neither leaves both alone
	v = svc.Update(ctx, biz, id, UpdateTableReq{Label: "renamed"}).Value()
	if v.QRStyle.Colour != "#157F3D" || !v.RequireGuestName {
		t.Fatalf("omitted style/guest-name must be preserved: %+v", v)
	}
	for name, bad := range map[string]QRStyle{
		"bad colour": {Colour: "blue", Frame: FrameCard},
		"bad frame":  {Colour: "#112233", Frame: "poster"},
		"long label": {Colour: "#112233", Frame: FrameCard, Label: strings.Repeat("x", 41)},
		"long cta":   {Colour: "#112233", Frame: FrameCard, CTA: strings.Repeat("x", 41)},
	} {
		bad := bad
		if r := svc.Update(ctx, biz, id, UpdateTableReq{QRStyle: &bad}); r.IsOk() || r.Failure().Code.Identity != CodeValidation.Identity {
			t.Errorf("%s should fail validation", name)
		}
	}
}

func TestQR_UsesSlugWhenSet(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	ctx := context.Background()
	biz := uuid.New()
	tb := svc.Create(ctx, biz, CreateTableReq{BranchID: uuid.NewString(), Label: "T1", Slug: sp("peppersoup-t01")}).Value()
	qr := svc.QR(ctx, biz, uuid.MustParse(tb.ID)).Value()
	if qr.URL != "https://getservd.io/m/peppersoup-t01" {
		t.Fatalf("the printed link should use the slug, got %s", qr.URL)
	}
	if qr.Token == "" || qr.Slug == nil {
		t.Fatalf("the random QR code stays available alongside the slug: %+v", qr)
	}
	svc.Update(ctx, biz, uuid.MustParse(tb.ID), UpdateTableReq{Slug: sp("")})
	if got := svc.QR(ctx, biz, uuid.MustParse(tb.ID)).Value().URL; got != "https://getservd.io/m/"+qr.Token {
		t.Fatalf("clearing the slug returns the link to the random code, got %s", got)
	}
}

func TestRecordScan_ResolvesASlug(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	ctx := context.Background()
	biz := uuid.New()
	tb := svc.Create(ctx, biz, CreateTableReq{BranchID: uuid.NewString(), Label: "T1", Slug: sp("scan-me-now")}).Value()
	assertOk(t, svc.RecordScan(ctx, "Scan-Me-Now", "Mozilla"), CodeScanRecorded)
	if f.scans[uuid.MustParse(tb.ID)] != 1 {
		t.Fatalf("a scan by slug should count against its table, got %d", f.scans[uuid.MustParse(tb.ID)])
	}
	assertOk(t, svc.RecordScan(ctx, "unknown-link", "Mozilla"), CodeScanRecorded) // unknown: ack, record nothing
}

func TestTableViews_CarryTheQRLink(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	ctx := context.Background()
	biz := uuid.New()
	a := svc.Create(ctx, biz, CreateTableReq{BranchID: uuid.NewString(), Label: "A"}).Value()
	b := svc.Create(ctx, biz, CreateTableReq{BranchID: uuid.NewString(), Label: "B", Slug: sp("b-link")}).Value()
	if a.QRURL == nil || !strings.HasPrefix(*a.QRURL, "https://getservd.io/m/") || strings.HasSuffix(*a.QRURL, "/m/") {
		t.Fatalf("create should return the QR link built from the minted code: %v", a.QRURL)
	}
	if b.QRURL == nil || *b.QRURL != "https://getservd.io/m/b-link" {
		t.Fatalf("a table with a slug links by slug: %v", b.QRURL)
	}
	// the owner list carries every row's link, from one batch read
	byLabel := map[string]*string{}
	for _, v := range svc.List(ctx, biz, TableListFilter{}).Value() {
		byLabel[v.Label] = v.QRURL
	}
	if byLabel["A"] == nil || *byLabel["A"] != *a.QRURL || byLabel["B"] == nil || *byLabel["B"] != "https://getservd.io/m/b-link" {
		t.Fatalf("list rows must carry their QR links: %v", byLabel)
	}
	// get / update / pause keep it too
	id := uuid.MustParse(a.ID)
	if v := svc.Get(ctx, biz, id).Value(); v.QRURL == nil || *v.QRURL != *a.QRURL {
		t.Fatalf("get: %v", v.QRURL)
	}
	if v := svc.Update(ctx, biz, id, UpdateTableReq{Label: "A2"}).Value(); v.QRURL == nil {
		t.Fatal("update must keep the link")
	}
	if v := svc.Pause(ctx, biz, id).Value(); v.QRURL == nil {
		t.Fatal("pause must keep the link")
	}
}

// ---- C-02: paging + bulk ----

type fakeAudit struct{ events []audit.Event }

func (a *fakeAudit) Write(ctx context.Context, e audit.Event) error {
	a.events = append(a.events, e)
	return nil
}

func seedTables(f *fakeRepo, biz uuid.UUID, n int) []uuid.UUID {
	ids := make([]uuid.UUID, 0, n)
	for i := 0; i < n; i++ {
		id := uuid.New()
		f.tables[id] = db.Table{ID: id, BusinessID: biz, BranchID: uuid.New(), Label: fmt.Sprintf("T%02d", i+1), Seats: 2, Status: StatusActive}
		ids = append(ids, id)
	}
	return ids
}

func TestListPage_PagesAndTotals(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	biz := uuid.New()
	seedTables(f, biz, 23)
	seedTables(f, uuid.New(), 5) // another business — never counted
	p1 := svc.ListPage(context.Background(), biz, TableListFilter{}, 1, 10)
	if !p1.IsOk() || p1.Value().Total != 23 || len(p1.Value().Tables) != 10 || p1.Value().Tables[0].Label != "T01" {
		t.Fatalf("page 1 wrong: %+v", p1.Value())
	}
	p3 := svc.ListPage(context.Background(), biz, TableListFilter{}, 3, 10)
	if len(p3.Value().Tables) != 3 {
		t.Fatalf("last page should hold 3, got %d", len(p3.Value().Tables))
	}
	q := "t2"
	ps := svc.ListPage(context.Background(), biz, TableListFilter{Search: &q}, 1, 10)
	if ps.Value().Total != 4 { // "t2" matches T20..T23 (T02 reads "t0" then "2")
		t.Fatalf("search total = %d, want 4", ps.Value().Total)
	}
	if bad := svc.ListPage(context.Background(), biz, TableListFilter{}, 1, 7); bad.Value().PageSize != 10 {
		t.Fatalf("an unsupported page size should fall back to 10, got %d", bad.Value().PageSize)
	}
}

func TestBulk_PauseDeleteAllMatchingAndAudit(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	au := &fakeAudit{}
	svc.WithAudit(au)
	biz := uuid.New()
	ids := seedTables(f, biz, 5)
	other := seedTables(f, uuid.New(), 1)

	// explicit ids incl. an already-paused one and a foreign-tenant id → per-table results, one audit entry
	t0 := f.tables[ids[0]]
	t0.Status = StatusPaused
	f.tables[ids[0]] = t0
	req := BulkReq{Action: BulkPause, IDs: []string{ids[0].String(), ids[1].String(), other[0].String()}}
	res := svc.Bulk(context.Background(), biz, "user-1", req)
	if !res.IsOk() {
		t.Fatalf("bulk failed: %s", res.Failure().Code.Identity)
	}
	r := res.Value()
	if r.Total != 3 || r.Succeeded != 2 || r.Failed != 1 {
		t.Fatalf("want 2 ok (already-paused counts) + 1 failed (foreign tenant), got %+v", r)
	}
	if r.Results[2].OK || r.Results[2].Code != CodeTableNotFound.Identity {
		t.Fatalf("a foreign-tenant id must report not-found, got %+v", r.Results[2])
	}
	if f.tables[other[0]].Status != StatusActive {
		t.Fatalf("another tenant's table must be untouched")
	}
	if len(au.events) != 1 {
		t.Fatalf("one audit entry per batch, got %d", len(au.events))
	}

	// all-matching delete re-evaluates the filter at execution time
	q := "t0"
	del := svc.Bulk(context.Background(), biz, "user-1", BulkReq{Action: BulkDelete, All: true, Filters: BulkFilters{Q: q}})
	if !del.IsOk() || del.Value().Succeeded != 5 {
		t.Fatalf("all-matching delete should remove all 5, got %+v", del.Value())
	}
	if len(f.matching(biz, TableListFilter{})) != 0 {
		t.Fatalf("tables should be gone")
	}
}

func TestBulk_ValidatesFirst(t *testing.T) {
	f := newFakeRepo()
	svc := newSvc(f)
	biz := uuid.New()
	ids := seedTables(f, biz, 2)
	assertFail(t, svc.Bulk(context.Background(), biz, "u", BulkReq{Action: "explode", IDs: []string{ids[0].String()}}), CodeBulkBadAction)
	assertFail(t, svc.Bulk(context.Background(), biz, "u", BulkReq{Action: BulkPause}), CodeBulkNothing)
	assertFail(t, svc.Bulk(context.Background(), biz, "u", BulkReq{Action: BulkPause, IDs: []string{"nope"}}), CodeValidation)
	many := make([]string, BulkMaxTables+1)
	for i := range many {
		many[i] = uuid.NewString()
	}
	assertFail(t, svc.Bulk(context.Background(), biz, "u", BulkReq{Action: BulkPause, IDs: many}), CodeBulkTooMany)
	bad := "not-a-uuid"
	assertFail(t, svc.Bulk(context.Background(), biz, "u", BulkReq{Action: BulkMoveArea, IDs: []string{ids[0].String()}, Payload: BulkPayload{AreaID: &bad}}), CodeValidation)
	if f.tables[ids[0]].Status != StatusActive {
		t.Fatalf("a rejected request must change nothing")
	}
}

func (f *fakeRepo) BranchInBusiness(ctx context.Context, businessID, branchID uuid.UUID) (bool, error) {
	return true, nil
}
func (f *fakeRepo) MenuGroupInBusiness(ctx context.Context, businessID, groupID uuid.UUID) (bool, error) {
	return true, nil
}

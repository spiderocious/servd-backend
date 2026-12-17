package menu

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// fakeRepo is an in-memory menu Repository sufficient for the guest-composition + pricing tests.
type fakeRepo struct {
	groups    []MenuGroupRow
	cats      map[uuid.UUID][]CategoryRow
	items     map[uuid.UUID][]ItemRow
	variations map[uuid.UUID][]VariationRow // by group
	sides     map[uuid.UUID][]SideRow       // by group
	avail     []AvailabilityRow
	variByID  map[uuid.UUID]VariationRow
	sideByID  map[uuid.UUID]SideRow
	itemByID  map[uuid.UUID]ItemRow
	tableGroups map[uuid.UUID][]uuid.UUID
}

func (f *fakeRepo) ListGroups(ctx context.Context, b uuid.UUID) ([]MenuGroupRow, error) { return f.groups, nil }
func (f *fakeRepo) GetGroup(ctx context.Context, b, g uuid.UUID) (MenuGroupRow, bool, error) {
	for _, x := range f.groups {
		if x.ID == g {
			return x, true, nil
		}
	}
	return MenuGroupRow{}, false, nil
}
func (f *fakeRepo) CreateGroup(ctx context.Context, b uuid.UUID, br *uuid.UUID, in GroupInput) (MenuGroupRow, error) {
	return MenuGroupRow{ID: uuid.New(), BusinessID: b, Name: in.Name}, nil
}
func (f *fakeRepo) UpdateGroup(ctx context.Context, b, g uuid.UUID, in GroupInput, live bool) (MenuGroupRow, error) {
	return MenuGroupRow{ID: g, BusinessID: b, Name: in.Name, Live: live}, nil
}
func (f *fakeRepo) DeleteGroup(ctx context.Context, b, g uuid.UUID) error { return nil }
func (f *fakeRepo) LiveGroupsForBranch(ctx context.Context, b uuid.UUID, br *uuid.UUID) ([]MenuGroupRow, error) {
	out := []MenuGroupRow{}
	for _, x := range f.groups {
		if x.Live {
			out = append(out, x)
		}
	}
	return out, nil
}
func (f *fakeRepo) GroupIDsForTable(ctx context.Context, t uuid.UUID) ([]uuid.UUID, error) {
	return f.tableGroups[t], nil
}
func (f *fakeRepo) ListCategories(ctx context.Context, g uuid.UUID) ([]CategoryRow, error) { return f.cats[g], nil }
func (f *fakeRepo) ListVisibleCategories(ctx context.Context, g uuid.UUID) ([]CategoryRow, error) {
	out := []CategoryRow{}
	for _, c := range f.cats[g] {
		if c.Visible {
			out = append(out, c)
		}
	}
	return out, nil
}
func (f *fakeRepo) CreateCategory(ctx context.Context, b, g uuid.UUID, in CategoryInput) (CategoryRow, error) {
	return CategoryRow{ID: uuid.New(), MenuGroupID: g, Name: in.Name, Visible: in.Visible}, nil
}
func (f *fakeRepo) CreateVariationSet(ctx context.Context, b, g uuid.UUID, name string) (db.VariationSet, error) {
	return db.VariationSet{ID: uuid.New(), MenuGroupID: g, Name: name}, nil
}
func (f *fakeRepo) CreateVariation(ctx context.Context, set uuid.UUID, in VariationInput) (VariationRow, error) {
	return VariationRow{ID: uuid.New(), VariationSetID: set, Label: in.Label, PriceMinor: in.PriceMinor}, nil
}
func (f *fakeRepo) ListVariationsForGroup(ctx context.Context, g uuid.UUID) ([]VariationRow, error) {
	return f.variations[g], nil
}
func (f *fakeRepo) GetVariation(ctx context.Context, id uuid.UUID) (VariationRow, bool, error) {
	v, ok := f.variByID[id]
	return v, ok, nil
}
func (f *fakeRepo) CreateSideSet(ctx context.Context, b, g uuid.UUID, name string) (db.SideSet, error) {
	return db.SideSet{ID: uuid.New(), MenuGroupID: g, Name: name}, nil
}
func (f *fakeRepo) CreateSide(ctx context.Context, set uuid.UUID, in SideInput) (SideRow, error) {
	return SideRow{ID: uuid.New(), SideSetID: set, Label: in.Label, PriceMinor: in.PriceMinor}, nil
}
func (f *fakeRepo) ListSidesForGroup(ctx context.Context, g uuid.UUID) ([]SideRow, error) { return f.sides[g], nil }
func (f *fakeRepo) ListSides(ctx context.Context, set uuid.UUID) ([]SideRow, error)       { return nil, nil }
func (f *fakeRepo) GetSide(ctx context.Context, id uuid.UUID) (SideRow, bool, error) {
	s, ok := f.sideByID[id]
	return s, ok, nil
}
func (f *fakeRepo) ListItems(ctx context.Context, g uuid.UUID) ([]ItemRow, error) { return f.items[g], nil }
func (f *fakeRepo) ListItemsForGuest(ctx context.Context, g uuid.UUID) ([]ItemRow, error) {
	out := []ItemRow{}
	for _, it := range f.items[g] {
		if it.Status != "hidden" {
			out = append(out, it)
		}
	}
	return out, nil
}
func (f *fakeRepo) GetItem(ctx context.Context, b, id uuid.UUID) (ItemRow, bool, error) {
	it, ok := f.itemByID[id]
	return it, ok, nil
}
func (f *fakeRepo) CreateItem(ctx context.Context, b, g uuid.UUID, in ItemInput) (ItemRow, error) {
	return ItemRow{ID: uuid.New(), MenuGroupID: g, Name: in.Name, Status: in.Status}, nil
}
func (f *fakeRepo) UpdateItem(ctx context.Context, b, id uuid.UUID, in ItemInput) (ItemRow, error) {
	return ItemRow{ID: id, Name: in.Name, Status: in.Status}, nil
}
func (f *fakeRepo) SetItemStatus(ctx context.Context, b, id uuid.UUID, s string) error { return nil }
func (f *fakeRepo) DeleteItem(ctx context.Context, b, id uuid.UUID) error              { return nil }
func (f *fakeRepo) ListAvailability(ctx context.Context, b uuid.UUID, br *uuid.UUID) ([]AvailabilityRow, error) {
	return f.avail, nil
}
func (f *fakeRepo) UpsertAvailability(ctx context.Context, b uuid.UUID, br *uuid.UUID, in AvailabilityInput, setBy *uuid.UUID) (AvailabilityRow, error) {
	tid, _ := uuid.Parse(in.TargetID)
	return AvailabilityRow{ID: uuid.New(), BusinessID: b, TargetKind: in.TargetKind, TargetID: tid, State: in.State}, nil
}
func (f *fakeRepo) GetTable(ctx context.Context, b, id uuid.UUID) (TableRow, bool, error) {
	return TableRow{ID: id, BusinessID: b}, true, nil
}

// fake token resolver + business info
type fakeTokens struct {
	scope GuestScope
	ok    bool
}

func (t fakeTokens) Resolve(ctx context.Context, token string) (GuestScope, bool) { return t.scope, t.ok }

type fakeBiz struct{}

func (fakeBiz) NameAndCurrency(ctx context.Context, b uuid.UUID) (string, string, bool) {
	return "Jollof Palace", "NGN", true
}

func pgu(id uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: id, Valid: true} }
func i64(v int64) *int64           { return &v }

func buildMenu() (*fakeRepo, GuestScope, uuid.UUID) {
	biz, branch, table := uuid.New(), uuid.New(), uuid.New()
	groupID := uuid.New()
	catID := uuid.New()
	varSetID := uuid.New()
	sideSetID := uuid.New()
	v1, v2 := uuid.New(), uuid.New()
	s1 := uuid.New()
	soldItem := uuid.New()
	okItem := uuid.New()

	f := &fakeRepo{
		cats:        map[uuid.UUID][]CategoryRow{},
		items:       map[uuid.UUID][]ItemRow{},
		variations:  map[uuid.UUID][]VariationRow{},
		sides:       map[uuid.UUID][]SideRow{},
		variByID:    map[uuid.UUID]VariationRow{},
		sideByID:    map[uuid.UUID]SideRow{},
		itemByID:    map[uuid.UUID]ItemRow{},
		tableGroups: map[uuid.UUID][]uuid.UUID{},
	}
	f.groups = []MenuGroupRow{{ID: groupID, BusinessID: biz, Name: "All day", Live: true}}
	f.cats[groupID] = []CategoryRow{{ID: catID, MenuGroupID: groupID, Name: "Mains", Visible: true}}

	// item with variations (from-price), one variation not offered (nil price)
	itemVar := ItemRow{ID: okItem, MenuGroupID: groupID, CategoryID: catID, BusinessID: biz, Name: "Jollof", Status: "available", VariationSetID: pgu(varSetID), SideSetID: pgu(sideSetID)}
	// item with base price, 86'd via overlay
	itemBase := ItemRow{ID: soldItem, MenuGroupID: groupID, CategoryID: catID, BusinessID: biz, Name: "Water", Status: "available", BasePriceMinor: i64(50000)}
	f.items[groupID] = []ItemRow{itemVar, itemBase}
	f.itemByID[okItem] = itemVar
	f.itemByID[soldItem] = itemBase

	f.variations[groupID] = []VariationRow{
		{ID: v1, VariationSetID: varSetID, Label: "Small", PriceMinor: i64(150000)},
		{ID: v2, VariationSetID: varSetID, Label: "Large", PriceMinor: nil}, // not offered
	}
	f.variByID[v1] = f.variations[groupID][0]
	f.variByID[v2] = f.variations[groupID][1]
	f.sides[groupID] = []SideRow{{ID: s1, SideSetID: sideSetID, Label: "Extra plantain", PriceMinor: 30000}}
	f.sideByID[s1] = f.sides[groupID][0]

	// overlay: 86 the base-price item (Water)
	f.avail = []AvailabilityRow{{ID: uuid.New(), BusinessID: biz, TargetKind: "item", TargetID: soldItem, State: "sold_out"}}

	return f, GuestScope{BusinessID: biz, BranchID: branch, TableID: table}, groupID
}

func TestGuestMenuComposition(t *testing.T) {
	f, scope, _ := buildMenu()
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN")
	res := svc.GuestMenuByToken(context.Background(), "QR")
	if !res.IsOk() {
		t.Fatalf("guest menu failed: %+v", res.Failure())
	}
	v := res.Value()
	if v.Business.Name != "Jollof Palace" || v.Currency != "NGN" {
		t.Fatalf("header wrong: %+v", v.Business)
	}
	if len(v.Categories) != 1 || len(v.Categories[0].Items) != 2 {
		t.Fatalf("want 1 category with 2 items, got %+v", v.Categories)
	}
	var jollof, water GuestItem
	for _, it := range v.Categories[0].Items {
		if it.Name == "Jollof" {
			jollof = it
		}
		if it.Name == "Water" {
			water = it
		}
	}
	// Jollof: from-price = min offered variation (Small 1500), Large has nil price → no Price
	if jollof.FromPrice == nil || jollof.FromPrice.Amount() != 150000 {
		t.Fatalf("want from-price 150000, got %+v", jollof.FromPrice)
	}
	if len(jollof.Variations) != 2 {
		t.Fatalf("want 2 variations, got %d", len(jollof.Variations))
	}
	for _, gv := range jollof.Variations {
		if gv.Label == "Large" && gv.Price != nil {
			t.Fatal("Large variation has nil price → must not be offered")
		}
	}
	if len(jollof.Sides) != 1 || jollof.Sides[0].Price.Amount() != 30000 {
		t.Fatalf("want 1 side at 30000, got %+v", jollof.Sides)
	}
	// Water: 86'd via overlay
	if !water.SoldOut {
		t.Fatal("Water should be sold out via the availability overlay")
	}
	if water.BasePrice == nil || water.BasePrice.Amount() != 50000 {
		t.Fatalf("want base price 50000, got %+v", water.BasePrice)
	}
	// FLAG-22: an item with no variations/sides (Water — the common case) must serialise its
	// variations/sides as JSON [] not null, or a client doing .filter()/.map() on them crashes.
	if water.Variations == nil || water.Sides == nil {
		t.Fatal("Water's Variations/Sides must be non-nil empty slices, not nil")
	}
	raw, err := json.Marshal(water)
	if err != nil {
		t.Fatalf("marshal water: %v", err)
	}
	if s := string(raw); !strings.Contains(s, `"variations":[]`) || !strings.Contains(s, `"sides":[]`) {
		t.Fatalf("want variations:[] and sides:[] on the wire, got %s", s)
	}
}

// TestListCategoriesReturnsNames guards FLAG-15: a group's categories must be refetchable by name so
// a client doesn't lose a category's name (and fall back to "Uncategorized") the moment it leaves the
// screen that created it. buildMenu seeds a "Mains" category under the group owned by `biz`.
func TestListCategoriesReturnsNames(t *testing.T) {
	f, scope, groupID := buildMenu()
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN")
	res := svc.ListCategories(context.Background(), scope.BusinessID, groupID)
	if !res.IsOk() {
		t.Fatalf("list categories failed: %+v", res.Failure())
	}
	cats := res.Value()
	if len(cats) != 1 || cats[0].Name != "Mains" {
		t.Fatalf("want one category named Mains, got %+v", cats)
	}
	if res.SuccessCode().Identity != "SV-MENU-OK-0015" {
		t.Fatalf("want SV-MENU-OK-0015, got %s", res.SuccessCode().Identity)
	}
}

// TestListCategoriesTenantScoped: a group that doesn't belong to the caller's business must not leak
// its categories — mustGroup returns group-not-found, same as the other owner-authoring reads.
func TestListCategoriesTenantScoped(t *testing.T) {
	f, scope, _ := buildMenu()
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN")
	res := svc.ListCategories(context.Background(), scope.BusinessID, uuid.New()) // unknown group
	if res.IsOk() {
		t.Fatal("listing categories of an unknown/foreign group should fail, not return data")
	}
}

func TestGuestMenuBadToken(t *testing.T) {
	f, _, _ := buildMenu()
	svc := NewService(f, fakeTokens{ok: false}, fakeBiz{}, "NGN")
	res := svc.GuestMenuByToken(context.Background(), "nope")
	if res.IsOk() || res.Failure().Code.Identity != CodeBadToken.Identity {
		t.Fatalf("want bad-token, got %+v", res)
	}
}

func TestPriceLine(t *testing.T) {
	f, scope, _ := buildMenu()
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN")
	var okItem, soldItem, v1, s1 uuid.UUID
	for id, it := range f.itemByID {
		if it.Name == "Jollof" {
			okItem = id
		}
		if it.Name == "Water" {
			soldItem = id
		}
	}
	for id, v := range f.variByID {
		if v.Label == "Small" {
			v1 = id
		}
	}
	for id := range f.sideByID {
		s1 = id
	}
	// Jollof Small + Extra plantain = 150000 + 30000 = 180000
	pl, err := svc.PriceLine(context.Background(), scope.BusinessID, &scope.BranchID, PriceLineReq{ItemID: okItem, VariationID: &v1, SideIDs: []uuid.UUID{s1}})
	if err != nil {
		t.Fatal(err)
	}
	if !pl.Available || pl.UnitPriceMinor != 180000 {
		t.Fatalf("want available 180000, got available=%v price=%d", pl.Available, pl.UnitPriceMinor)
	}
	if pl.VariationLabel == nil || *pl.VariationLabel != "Small" {
		t.Fatalf("want variation label Small, got %+v", pl.VariationLabel)
	}
	// Water is 86'd → not available
	pl2, _ := svc.PriceLine(context.Background(), scope.BusinessID, &scope.BranchID, PriceLineReq{ItemID: soldItem})
	if pl2.Available {
		t.Fatal("86'd item must not be available for ordering")
	}
}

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
	groups          []MenuGroupRow
	cats            map[uuid.UUID][]CategoryRow
	items           map[uuid.UUID][]ItemRow
	variations      map[uuid.UUID][]VariationRow // by group
	sides           map[uuid.UUID][]SideRow      // by group
	avail           []AvailabilityRow
	variByID        map[uuid.UUID]VariationRow
	sideByID        map[uuid.UUID]SideRow
	itemByID        map[uuid.UUID]ItemRow
	tableGroups     map[uuid.UUID][]uuid.UUID
	variationSets   map[uuid.UUID][]db.VariationSet // by group
	sideSets        map[uuid.UUID][]db.SideSet      // by group
	variationsBySet map[uuid.UUID][]VariationRow    // by set
	sidesBySet      map[uuid.UUID][]SideRow         // by set
}

func (f *fakeRepo) ListGroups(ctx context.Context, b uuid.UUID) ([]MenuGroupRow, error) {
	return f.groups, nil
}
func (f *fakeRepo) GetGroup(ctx context.Context, b, g uuid.UUID) (MenuGroupRow, bool, error) {
	for _, x := range f.groups {
		// tenant-scoped like the real query (WHERE id = $1 AND business_id = $2)
		if x.ID == g && x.BusinessID == b {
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
func (f *fakeRepo) ListCategories(ctx context.Context, g uuid.UUID) ([]CategoryRow, error) {
	return f.cats[g], nil
}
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
	row := CategoryRow{ID: uuid.New(), MenuGroupID: g, BusinessID: b, Name: in.Name, Visible: in.Visible, SortOrder: in.SortOrder}
	if f.cats == nil {
		f.cats = map[uuid.UUID][]CategoryRow{}
	}
	f.cats[g] = append(f.cats[g], row)
	return row, nil
}
func (f *fakeRepo) UpdateCategory(ctx context.Context, b, categoryID uuid.UUID, in CategoryInput) (CategoryRow, bool, error) {
	for g, list := range f.cats {
		for i := range list {
			if list[i].ID == categoryID && list[i].BusinessID == b {
				list[i].Name = in.Name
				list[i].Visible = in.Visible
				list[i].SortOrder = in.SortOrder
				f.cats[g] = list
				return list[i], true, nil
			}
		}
	}
	return CategoryRow{}, false, nil
}
func (f *fakeRepo) CreateVariationSet(ctx context.Context, b, g uuid.UUID, name string) (db.VariationSet, error) {
	set := db.VariationSet{ID: uuid.New(), MenuGroupID: g, BusinessID: b, Name: name}
	if f.variationSets == nil {
		f.variationSets = map[uuid.UUID][]db.VariationSet{}
	}
	f.variationSets[g] = append(f.variationSets[g], set)
	return set, nil
}
func (f *fakeRepo) CreateVariation(ctx context.Context, set uuid.UUID, in VariationInput) (VariationRow, error) {
	row := VariationRow{ID: uuid.New(), VariationSetID: set, Label: in.Label, PriceMinor: in.PriceMinor, SortOrder: in.SortOrder}
	if f.variationsBySet == nil {
		f.variationsBySet = map[uuid.UUID][]VariationRow{}
	}
	f.variationsBySet[set] = append(f.variationsBySet[set], row)
	return row, nil
}
func (f *fakeRepo) ListVariationSets(ctx context.Context, g uuid.UUID) ([]db.VariationSet, error) {
	return f.variationSets[g], nil
}
func (f *fakeRepo) ListVariations(ctx context.Context, set uuid.UUID) ([]VariationRow, error) {
	return f.variationsBySet[set], nil
}
func (f *fakeRepo) ListVariationsForGroup(ctx context.Context, g uuid.UUID) ([]VariationRow, error) {
	return f.variations[g], nil
}
func (f *fakeRepo) GetVariation(ctx context.Context, id uuid.UUID) (VariationRow, bool, error) {
	v, ok := f.variByID[id]
	return v, ok, nil
}
func (f *fakeRepo) CreateSideSet(ctx context.Context, b, g uuid.UUID, name string) (db.SideSet, error) {
	set := db.SideSet{ID: uuid.New(), MenuGroupID: g, BusinessID: b, Name: name}
	if f.sideSets == nil {
		f.sideSets = map[uuid.UUID][]db.SideSet{}
	}
	f.sideSets[g] = append(f.sideSets[g], set)
	return set, nil
}
func (f *fakeRepo) CreateSide(ctx context.Context, set uuid.UUID, in SideInput) (SideRow, error) {
	row := SideRow{ID: uuid.New(), SideSetID: set, Label: in.Label, PriceMinor: in.PriceMinor, SortOrder: in.SortOrder}
	if f.sidesBySet == nil {
		f.sidesBySet = map[uuid.UUID][]SideRow{}
	}
	f.sidesBySet[set] = append(f.sidesBySet[set], row)
	return row, nil
}
func (f *fakeRepo) ListSideSets(ctx context.Context, g uuid.UUID) ([]db.SideSet, error) {
	return f.sideSets[g], nil
}
func (f *fakeRepo) ListSidesForGroup(ctx context.Context, g uuid.UUID) ([]SideRow, error) {
	return f.sides[g], nil
}
func (f *fakeRepo) ListSides(ctx context.Context, set uuid.UUID) ([]SideRow, error) {
	return f.sidesBySet[set], nil
}
func (f *fakeRepo) GetSide(ctx context.Context, id uuid.UUID) (SideRow, bool, error) {
	s, ok := f.sideByID[id]
	return s, ok, nil
}
func (f *fakeRepo) ListItems(ctx context.Context, g uuid.UUID) ([]ItemRow, error) {
	return f.items[g], nil
}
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

func (t fakeTokens) Resolve(ctx context.Context, token string) (GuestScope, bool) {
	return t.scope, t.ok
}

type fakeBiz struct {
	// prefs override for #30 guest-settings tests; zero value (prefsSet=false) ⇒ GuestPrefs returns
	// ok=false and the service uses its defaults.
	prefsSet    bool
	showPrep    bool
	showSoldOut bool
	tips        bool
	tipPct      int
	taxIncluded bool
}

func (fakeBiz) NameAndCurrency(ctx context.Context, b uuid.UUID) (string, string, bool) {
	return "Jollof Palace", "NGN", true
}

func (f fakeBiz) GuestPrefs(ctx context.Context, b uuid.UUID) (bool, bool, bool, int, bool, bool) {
	if !f.prefsSet {
		return true, true, true, 10, false, false
	}
	return f.showPrep, f.showSoldOut, f.tips, f.tipPct, f.taxIncluded, true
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

// TestGuestMenu_PreferencesDefault proves the #30 guest settings default to all-on when the business
// has no prefs (ok=false), and sold-out dishes are KEPT (greyed, not hidden).
func TestGuestMenu_PreferencesDefault(t *testing.T) {
	f, scope, _ := buildMenu()
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN") // prefsSet=false
	v := svc.GuestMenuByToken(context.Background(), "QR").Value()
	if !v.Settings.ShowPrepTimes || !v.Settings.ShowSoldOut || !v.Settings.TipsEnabled || v.Settings.DefaultTipPercent != 10 {
		t.Fatalf("default guest settings wrong: %+v", v.Settings)
	}
	// Water (sold out) still present when ShowSoldOut is on.
	if len(v.Categories) != 1 || len(v.Categories[0].Items) != 2 {
		t.Fatalf("sold-out item should be kept when ShowSoldOut on: %+v", v.Categories)
	}
}

// TestGuestMenu_HideSoldOutAndPrep proves the owner toggles bite: sold-out dishes vanish and prep
// minutes are stripped from the payload.
func TestGuestMenu_HideSoldOutAndPrep(t *testing.T) {
	f, scope, _ := buildMenu()
	biz := fakeBiz{prefsSet: true, showPrep: false, showSoldOut: false, tips: false, tipPct: 15}
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, biz, "NGN")
	v := svc.GuestMenuByToken(context.Background(), "QR").Value()

	if v.Settings.ShowSoldOut || v.Settings.ShowPrepTimes || v.Settings.TipsEnabled || v.Settings.DefaultTipPercent != 15 {
		t.Fatalf("settings not surfaced: %+v", v.Settings)
	}
	// Water (sold out) must be hidden entirely → only Jollof remains.
	if len(v.Categories) != 1 || len(v.Categories[0].Items) != 1 || v.Categories[0].Items[0].Name != "Jollof" {
		t.Fatalf("sold-out item should be hidden when ShowSoldOut off: %+v", v.Categories)
	}
	// prep minutes stripped
	for _, it := range v.Categories[0].Items {
		if it.PrepMinutes != nil {
			t.Fatalf("prep minutes must be nil when ShowPrepTimes off, got %v", *it.PrepMinutes)
		}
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

// #23: an existing category can be renamed / hidden / reordered via UpdateCategory, tenant-scoped.
func TestUpdateCategory_RenameHideReorder(t *testing.T) {
	f, scope, groupID := buildMenu()
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN")

	// Create a category (CreateCategory stamps BusinessID so the tenant check can bite).
	cr := svc.CreateCategory(context.Background(), scope.BusinessID, groupID, CategoryInput{Name: "Starters", Visible: true, SortOrder: 1})
	if !cr.IsOk() {
		t.Fatalf("create category: %+v", cr.Failure())
	}
	catID := uuid.MustParse(cr.Value().ID)

	// Rename + hide + reorder.
	up := svc.UpdateCategory(context.Background(), scope.BusinessID, catID, CategoryInput{Name: "Small chops", Visible: false, SortOrder: 3})
	if !up.IsOk() {
		t.Fatalf("update category: %+v", up.Failure())
	}
	if up.SuccessCode().Identity != CodeCategoryUpdated.Identity {
		t.Fatalf("want %s, got %s", CodeCategoryUpdated.Identity, up.SuccessCode().Identity)
	}
	v := up.Value()
	if v.Name != "Small chops" || v.Visible != false || v.SortOrder != 3 {
		t.Fatalf("updated view wrong: %+v", v)
	}

	// Blank name is rejected.
	if r := svc.UpdateCategory(context.Background(), scope.BusinessID, catID, CategoryInput{Name: "  "}); r.IsOk() || r.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("blank name should fail validation, got %+v", r)
	}
}

// #23: updating a category that isn't in the caller's business is a 404, not a server error.
func TestUpdateCategory_TenantScoped(t *testing.T) {
	f, scope, _ := buildMenu()
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN")
	r := svc.UpdateCategory(context.Background(), scope.BusinessID, uuid.New(), CategoryInput{Name: "X"})
	if r.IsOk() || r.Failure().Code.Identity != CodeCategoryNotFound.Identity {
		t.Fatalf("want category-not-found, got %+v", r)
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

// ---- #22: variation / side set owner authoring ----

// TestCreateAndListVariationSet: the owner composes a size set under a group; it persists with ids
// and reads back via the list endpoint with its variations and prices intact (so the dish editor can
// attach the returned set id to an item).
func TestCreateAndListVariationSet(t *testing.T) {
	f, scope, groupID := buildMenu()
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN")

	in := VariationSetInput{Name: "Size", Variations: []VariationInput{
		{Label: "Small", PriceMinor: i64(150000)},
		{Label: "Large", PriceMinor: i64(220000)},
	}}
	res := svc.CreateVariationSet(context.Background(), scope.BusinessID, groupID, in)
	if !res.IsOk() {
		t.Fatalf("create variation set failed: %+v", res.Failure())
	}
	set := res.Value()
	if set.ID == "" || set.Name != "Size" || len(set.Variations) != 2 {
		t.Fatalf("unexpected set: %+v", set)
	}
	if set.Variations[0].Price == nil || set.Variations[0].Price.Amount() != 150000 {
		t.Fatalf("want Small priced 150000, got %+v", set.Variations[0].Price)
	}
	if res.SuccessCode().Identity != CodeAddonSaved.Identity {
		t.Fatalf("want %s, got %s", CodeAddonSaved.Identity, res.SuccessCode().Identity)
	}

	list := svc.ListVariationSets(context.Background(), scope.BusinessID, groupID)
	if !list.IsOk() {
		t.Fatalf("list variation sets failed: %+v", list.Failure())
	}
	sets := list.Value()
	if len(sets) != 1 || sets[0].Name != "Size" || len(sets[0].Variations) != 2 {
		t.Fatalf("want one set 'Size' with 2 variations, got %+v", sets)
	}
	if list.SuccessCode().Identity != "SV-MENU-OK-0017" {
		t.Fatalf("want SV-MENU-OK-0017, got %s", list.SuccessCode().Identity)
	}
}

// TestCreateAndListSideSet: same round trip for add-ons; a free (0-priced) add-on is valid.
func TestCreateAndListSideSet(t *testing.T) {
	f, scope, groupID := buildMenu()
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN")

	in := SideSetInput{Name: "Extras", Sides: []SideInput{
		{Label: "Extra plantain", PriceMinor: 30000},
		{Label: "No pepper", PriceMinor: 0}, // free add-on
	}}
	res := svc.CreateSideSet(context.Background(), scope.BusinessID, groupID, in)
	if !res.IsOk() {
		t.Fatalf("create side set failed: %+v", res.Failure())
	}
	set := res.Value()
	if len(set.Sides) != 2 || set.Sides[1].Price.Amount() != 0 {
		t.Fatalf("want 2 sides incl. a free one, got %+v", set.Sides)
	}

	list := svc.ListSideSets(context.Background(), scope.BusinessID, groupID)
	if !list.IsOk() {
		t.Fatalf("list side sets failed: %+v", list.Failure())
	}
	if len(list.Value()) != 1 || list.SuccessCode().Identity != "SV-MENU-OK-0018" {
		t.Fatalf("want one side set + SV-MENU-OK-0018, got %+v code=%s", list.Value(), list.SuccessCode().Identity)
	}
}

// TestVariationSetValidation: empty name or no variations is rejected; a foreign group is not found.
func TestVariationSetValidation(t *testing.T) {
	f, scope, groupID := buildMenu()
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN")

	if r := svc.CreateVariationSet(context.Background(), scope.BusinessID, groupID, VariationSetInput{Name: "", Variations: []VariationInput{{Label: "S", PriceMinor: i64(1)}}}); r.IsOk() {
		t.Fatal("empty set name should fail")
	}
	if r := svc.CreateVariationSet(context.Background(), scope.BusinessID, groupID, VariationSetInput{Name: "Size"}); r.IsOk() {
		t.Fatal("a set with no variations should fail")
	}
	if r := svc.CreateVariationSet(context.Background(), scope.BusinessID, uuid.New(), VariationSetInput{Name: "Size", Variations: []VariationInput{{Label: "S", PriceMinor: i64(1)}}}); r.IsOk() {
		t.Fatal("creating a set under a foreign/unknown group should fail (tenant scope)")
	}
}

func (f *fakeRepo) ItemRefsOK(ctx context.Context, b, g uuid.UUID, in ItemInput) (bool, error) {
	return true, nil
}

func (f *fakeRepo) BranchInBusiness(ctx context.Context, b, br uuid.UUID) (bool, error) {
	return true, nil
}

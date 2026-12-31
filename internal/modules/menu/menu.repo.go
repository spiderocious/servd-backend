package menu

import (
	"context"
	"errors"
	"strings"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepo struct{ q *db.Queries }

func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{q: db.New(pool)} }

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}
func optUUIDStr(s *string) pgtype.UUID {
	if s == nil {
		return pgtype.UUID{}
	}
	id, err := uuid.Parse(*s)
	if err != nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: id, Valid: true}
}

// --- groups ---

func (r *pgRepo) ListGroups(ctx context.Context, businessID uuid.UUID) ([]MenuGroupRow, error) {
	return r.q.ListMenuGroups(ctx, businessID)
}
func (r *pgRepo) GetGroup(ctx context.Context, businessID, groupID uuid.UUID) (MenuGroupRow, bool, error) {
	row, err := r.q.GetMenuGroup(ctx, db.GetMenuGroupParams{ID: groupID, BusinessID: businessID})
	if isNoRows(err) {
		return MenuGroupRow{}, false, nil
	}
	return row, err == nil, err
}
func (r *pgRepo) CreateGroup(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, in GroupInput) (MenuGroupRow, error) {
	sched := in.Schedule
	if sched == "" {
		sched = "[]"
	}
	live := false
	if in.Live != nil {
		live = *in.Live
	}
	return r.q.CreateMenuGroup(ctx, db.CreateMenuGroupParams{
		BusinessID: businessID, BranchID: optUUID(branchID), Name: in.Name, Color: in.Color,
		ZOrder: in.ZOrder, Live: live, Schedule: sched,
	})
}
func (r *pgRepo) UpdateGroup(ctx context.Context, businessID, groupID uuid.UUID, in GroupInput, live bool) (MenuGroupRow, error) {
	sched := in.Schedule
	if sched == "" {
		sched = "[]"
	}
	return r.q.UpdateMenuGroup(ctx, db.UpdateMenuGroupParams{
		ID: groupID, BusinessID: businessID, Name: in.Name, Color: in.Color,
		ZOrder: in.ZOrder, Live: live, Schedule: sched,
	})
}
func (r *pgRepo) DeleteGroup(ctx context.Context, businessID, groupID uuid.UUID) error {
	return r.q.DeleteMenuGroup(ctx, db.DeleteMenuGroupParams{ID: groupID, BusinessID: businessID})
}
func (r *pgRepo) LiveGroupsForBranch(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID) ([]MenuGroupRow, error) {
	return r.q.ListLiveMenuGroupsForBranch(ctx, db.ListLiveMenuGroupsForBranchParams{BusinessID: businessID, BranchID: optUUID(branchID)})
}
func (r *pgRepo) GroupIDsForTable(ctx context.Context, tableID uuid.UUID) ([]uuid.UUID, error) {
	return r.q.ListMenuGroupIDsForTable(ctx, tableID)
}

// --- categories ---

func (r *pgRepo) ListCategories(ctx context.Context, groupID uuid.UUID) ([]CategoryRow, error) {
	return r.q.ListCategories(ctx, groupID)
}
func (r *pgRepo) ListVisibleCategories(ctx context.Context, groupID uuid.UUID) ([]CategoryRow, error) {
	return r.q.ListVisibleCategories(ctx, groupID)
}
func (r *pgRepo) CreateCategory(ctx context.Context, businessID, groupID uuid.UUID, in CategoryInput) (CategoryRow, error) {
	return r.q.CreateCategory(ctx, db.CreateCategoryParams{
		MenuGroupID: groupID, BusinessID: businessID, Name: in.Name, Visible: in.Visible, SortOrder: in.SortOrder,
	})
}

// UpdateCategory renames / hides / reorders a category (#23), tenant-scoped by business_id in the
// WHERE. A category not in this business returns found=false (pgx.ErrNoRows), which the service maps
// to a 404 rather than a server error.
func (r *pgRepo) UpdateCategory(ctx context.Context, businessID, categoryID uuid.UUID, in CategoryInput) (CategoryRow, bool, error) {
	row, err := r.q.UpdateCategory(ctx, db.UpdateCategoryParams{
		ID: categoryID, BusinessID: businessID, Name: in.Name, Visible: in.Visible, SortOrder: in.SortOrder,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return CategoryRow{}, false, nil
	}
	if err != nil {
		return CategoryRow{}, false, err
	}
	return row, true, nil
}

// --- variation / side sets ---

func (r *pgRepo) CreateVariationSet(ctx context.Context, businessID, groupID uuid.UUID, name string) (db.VariationSet, error) {
	return r.q.CreateVariationSet(ctx, db.CreateVariationSetParams{MenuGroupID: groupID, BusinessID: businessID, Name: name})
}
func (r *pgRepo) CreateVariation(ctx context.Context, setID uuid.UUID, in VariationInput) (VariationRow, error) {
	return r.q.CreateVariation(ctx, db.CreateVariationParams{VariationSetID: setID, Label: in.Label, PriceMinor: in.PriceMinor, SortOrder: in.SortOrder})
}
func (r *pgRepo) ListVariationSets(ctx context.Context, groupID uuid.UUID) ([]db.VariationSet, error) {
	return r.q.ListVariationSets(ctx, groupID)
}
func (r *pgRepo) ListVariations(ctx context.Context, setID uuid.UUID) ([]VariationRow, error) {
	return r.q.ListVariations(ctx, setID)
}
func (r *pgRepo) ListVariationsForGroup(ctx context.Context, groupID uuid.UUID) ([]VariationRow, error) {
	return r.q.ListVariationsForGroup(ctx, groupID)
}
func (r *pgRepo) GetVariation(ctx context.Context, id uuid.UUID) (VariationRow, bool, error) {
	row, err := r.q.GetVariation(ctx, id)
	if isNoRows(err) {
		return VariationRow{}, false, nil
	}
	return row, err == nil, err
}
func (r *pgRepo) CreateSideSet(ctx context.Context, businessID, groupID uuid.UUID, name string) (db.SideSet, error) {
	return r.q.CreateSideSet(ctx, db.CreateSideSetParams{MenuGroupID: groupID, BusinessID: businessID, Name: name})
}
func (r *pgRepo) CreateSide(ctx context.Context, setID uuid.UUID, in SideInput) (SideRow, error) {
	return r.q.CreateSide(ctx, db.CreateSideParams{SideSetID: setID, Label: in.Label, PriceMinor: in.PriceMinor, SortOrder: in.SortOrder})
}
func (r *pgRepo) ListSideSets(ctx context.Context, groupID uuid.UUID) ([]db.SideSet, error) {
	return r.q.ListSideSets(ctx, groupID)
}
func (r *pgRepo) ListSidesForGroup(ctx context.Context, groupID uuid.UUID) ([]SideRow, error) {
	return r.q.ListSidesForGroup(ctx, groupID)
}
func (r *pgRepo) ListSides(ctx context.Context, setID uuid.UUID) ([]SideRow, error) {
	return r.q.ListSides(ctx, setID)
}
func (r *pgRepo) GetSide(ctx context.Context, id uuid.UUID) (SideRow, bool, error) {
	row, err := r.q.GetSide(ctx, id)
	if isNoRows(err) {
		return SideRow{}, false, nil
	}
	return row, err == nil, err
}

// --- items ---

func (r *pgRepo) ListItems(ctx context.Context, groupID uuid.UUID) ([]ItemRow, error) {
	return r.q.ListItems(ctx, groupID)
}
func (r *pgRepo) ListItemsForGuest(ctx context.Context, groupID uuid.UUID) ([]ItemRow, error) {
	return r.q.ListItemsForGuest(ctx, groupID)
}
func (r *pgRepo) GetItem(ctx context.Context, businessID, itemID uuid.UUID) (ItemRow, bool, error) {
	row, err := r.q.GetItem(ctx, db.GetItemParams{ID: itemID, BusinessID: businessID})
	if isNoRows(err) {
		return ItemRow{}, false, nil
	}
	return row, err == nil, err
}
func (r *pgRepo) CreateItem(ctx context.Context, businessID, groupID uuid.UUID, in ItemInput) (ItemRow, error) {
	catID, _ := uuid.Parse(in.CategoryID)
	return r.q.CreateItem(ctx, db.CreateItemParams{
		MenuGroupID: groupID, CategoryID: catID, BusinessID: businessID, Name: in.Name,
		Tag: in.Tag, Description: in.Description, PhotoUrl: in.PhotoURL, PrepMinutes: in.PrepMinutes,
		Popular: in.Popular, Status: in.Status, BasePriceMinor: in.BasePriceMinor,
		VariationSetID: optUUIDStr(in.VariationSetID), SideSetID: optUUIDStr(in.SideSetID), SortOrder: in.SortOrder,
	})
}
func (r *pgRepo) UpdateItem(ctx context.Context, businessID, itemID uuid.UUID, in ItemInput) (ItemRow, error) {
	catID, _ := uuid.Parse(in.CategoryID)
	return r.q.UpdateItem(ctx, db.UpdateItemParams{
		ID: itemID, BusinessID: businessID, Name: in.Name, Tag: in.Tag, Description: in.Description,
		PhotoUrl: in.PhotoURL, PrepMinutes: in.PrepMinutes, Popular: in.Popular, Status: in.Status,
		BasePriceMinor: in.BasePriceMinor, CategoryID: catID,
		VariationSetID: optUUIDStr(in.VariationSetID), SideSetID: optUUIDStr(in.SideSetID), SortOrder: in.SortOrder,
	})
}
func (r *pgRepo) SetItemStatus(ctx context.Context, businessID, itemID uuid.UUID, status string) error {
	return r.q.SetItemStatus(ctx, db.SetItemStatusParams{ID: itemID, BusinessID: businessID, Status: status})
}
func (r *pgRepo) DeleteItem(ctx context.Context, businessID, itemID uuid.UUID) error {
	return r.q.DeleteItem(ctx, db.DeleteItemParams{ID: itemID, BusinessID: businessID})
}

// --- availability ---

func (r *pgRepo) ListAvailability(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID) ([]AvailabilityRow, error) {
	return r.q.ListAvailabilityForBranch(ctx, db.ListAvailabilityForBranchParams{BusinessID: businessID, BranchID: optUUID(branchID)})
}
func (r *pgRepo) UpsertAvailability(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, in AvailabilityInput, setBy *uuid.UUID) (AvailabilityRow, error) {
	tid, _ := uuid.Parse(in.TargetID)
	return r.q.UpsertAvailability(ctx, db.UpsertAvailabilityParams{
		BusinessID: businessID, BranchID: optUUID(branchID), TargetKind: in.TargetKind,
		TargetID: tid, State: in.State, Until: in.Until, SetBy: optUUID(setBy),
	})
}

// --- tables ---

func (r *pgRepo) GetTable(ctx context.Context, businessID, tableID uuid.UUID) (TableRow, bool, error) {
	row, err := r.q.GetTable(ctx, db.GetTableParams{ID: tableID, BusinessID: businessID})
	if isNoRows(err) {
		return TableRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) ItemRefsOK(ctx context.Context, businessID, groupID uuid.UUID, in ItemInput) (bool, error) {
	opt := func(p *string) pgtype.UUID {
		if p == nil {
			return pgtype.UUID{}
		}
		id, err := uuid.Parse(strings.TrimSpace(*p))
		if err != nil {
			return pgtype.UUID{Bytes: uuid.Nil, Valid: true} // an unparseable id can never match: refused
		}
		return pgtype.UUID{Bytes: id, Valid: true}
	}
	cat := pgtype.UUID{}
	if id, err := uuid.Parse(strings.TrimSpace(in.CategoryID)); err == nil {
		cat = pgtype.UUID{Bytes: id, Valid: true}
	}
	row, err := r.q.ItemRefsInGroup(ctx, db.ItemRefsInGroupParams{CategoryID: cat, GroupID: groupID, BusinessID: businessID, VariationSetID: opt(in.VariationSetID), SideSetID: opt(in.SideSetID)})
	if err != nil {
		return false, err
	}
	b := func(x *bool) bool { return x != nil && *x }
	return b(row.CategoryOk) && b(row.VariationOk) && b(row.SideOk), nil
}

func (r *pgRepo) BranchInBusiness(ctx context.Context, businessID, branchID uuid.UUID) (bool, error) {
	return r.q.MenuBranchInBusiness(ctx, db.MenuBranchInBusinessParams{ID: branchID, BusinessID: businessID})
}

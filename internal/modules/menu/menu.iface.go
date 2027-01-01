package menu

import (
	"context"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
)

// Service is the menu module's cross-module seam (RFC §9c). The order module prices a line by
// resolving an item + variation + sides through here, and reads availability to reject a sold-out
// line; the owner "preview as guest" reuses the guest composition.
type Service interface {
	// PriceLine resolves an item (and optional variation + sides) to its unit price in minor units,
	// snapshotting the labels, and reports whether the target is currently available. Used by the
	// order module to price + snapshot a line (RFC §3d.ii).
	PriceLine(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, req PriceLineReq) (PricedLine, error)
}

// PriceLineReq asks to price one order line.
type PriceLineReq struct {
	ItemID      uuid.UUID
	VariationID *uuid.UUID
	SideIDs     []uuid.UUID
	TableID     *uuid.UUID // when set, the dish must be on a menu this table is allowed to serve
}

// PricedLine is the resolved, snapshotted pricing for a line.
type PricedLine struct {
	ItemName       string
	VariationLabel *string
	SideLabels     []string
	UnitPriceMinor int64 // item/variation base + sum of side prices
	Available      bool
	Reason         string // when not available: "item" | "variation" | "side"
}

// Repository is the Postgres persistence seam for the menu domain.
type Repository interface {
	// groups
	ListGroups(ctx context.Context, businessID uuid.UUID) ([]MenuGroupRow, error)
	GetGroup(ctx context.Context, businessID, groupID uuid.UUID) (MenuGroupRow, bool, error)
	CreateGroup(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, in GroupInput) (MenuGroupRow, error)
	UpdateGroup(ctx context.Context, businessID, groupID uuid.UUID, in GroupInput, live bool) (MenuGroupRow, error)
	DeleteGroup(ctx context.Context, businessID, groupID uuid.UUID) error
	LiveGroupsForBranch(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID) ([]MenuGroupRow, error)
	GroupIDsForTable(ctx context.Context, tableID uuid.UUID) ([]uuid.UUID, error)

	// categories
	// ItemRefsOK reports whether the category / variation set / side set an item points at belong to the same
	// restaurant and menu group (a foreign or cross-group id must be refused, not stored).
	BranchInBusiness(ctx context.Context, businessID, branchID uuid.UUID) (bool, error)
	ItemRefsOK(ctx context.Context, businessID, groupID uuid.UUID, in ItemInput) (bool, error)
	ListCategories(ctx context.Context, groupID uuid.UUID) ([]CategoryRow, error)
	ListVisibleCategories(ctx context.Context, groupID uuid.UUID) ([]CategoryRow, error)
	CreateCategory(ctx context.Context, businessID, groupID uuid.UUID, in CategoryInput) (CategoryRow, error)
	UpdateCategory(ctx context.Context, businessID, categoryID uuid.UUID, in CategoryInput) (CategoryRow, bool, error)

	// variation + side sets
	CreateVariationSet(ctx context.Context, businessID, groupID uuid.UUID, name string) (db.VariationSet, error)
	CreateVariation(ctx context.Context, setID uuid.UUID, in VariationInput) (VariationRow, error)
	ListVariationSets(ctx context.Context, groupID uuid.UUID) ([]db.VariationSet, error)
	ListVariations(ctx context.Context, setID uuid.UUID) ([]VariationRow, error)
	ListVariationsForGroup(ctx context.Context, groupID uuid.UUID) ([]VariationRow, error)
	GetVariation(ctx context.Context, id uuid.UUID) (VariationRow, bool, error)
	CreateSideSet(ctx context.Context, businessID, groupID uuid.UUID, name string) (db.SideSet, error)
	CreateSide(ctx context.Context, setID uuid.UUID, in SideInput) (SideRow, error)
	ListSideSets(ctx context.Context, groupID uuid.UUID) ([]db.SideSet, error)
	ListSidesForGroup(ctx context.Context, groupID uuid.UUID) ([]SideRow, error)
	ListSides(ctx context.Context, setID uuid.UUID) ([]SideRow, error)
	GetSide(ctx context.Context, id uuid.UUID) (SideRow, bool, error)

	// items
	ListItems(ctx context.Context, groupID uuid.UUID) ([]ItemRow, error)
	ListItemsForGuest(ctx context.Context, groupID uuid.UUID) ([]ItemRow, error)
	GetItem(ctx context.Context, businessID, itemID uuid.UUID) (ItemRow, bool, error)
	CreateItem(ctx context.Context, businessID, groupID uuid.UUID, in ItemInput) (ItemRow, error)
	UpdateItem(ctx context.Context, businessID, itemID uuid.UUID, in ItemInput) (ItemRow, error)
	SetItemStatus(ctx context.Context, businessID, itemID uuid.UUID, status string) error
	DeleteItem(ctx context.Context, businessID, itemID uuid.UUID) error

	// availability (86-board)
	ListAvailability(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID) ([]AvailabilityRow, error)
	UpsertAvailability(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, in AvailabilityInput, setBy *uuid.UUID) (AvailabilityRow, error)

	// tables
	GetTable(ctx context.Context, businessID, tableID uuid.UUID) (TableRow, bool, error)
}

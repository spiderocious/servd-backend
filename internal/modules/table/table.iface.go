package table

import (
	"context"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// Repository is the Postgres seam for tables, their QR tokens, menu-group assignment, and scans.
// Tenant-scoped on business_id throughout (cross-tenant reads return not-found at the service).
type Repository interface {
	Create(ctx context.Context, p db.CreateTableParams) (db.Table, error)
	Get(ctx context.Context, businessID, id uuid.UUID) (db.Table, bool, error)
	ListForBusiness(ctx context.Context, businessID uuid.UUID, f TableListFilter) ([]db.Table, error)
	ListForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.Table, error)
	// C-02: numbered paging + the ids behind an "all matching" bulk selection.
	ListPage(ctx context.Context, businessID uuid.UUID, f TableListFilter, limit, offset int32) ([]db.Table, int64, error)
	ListIDsMatching(ctx context.Context, businessID uuid.UUID, f TableListFilter, limit int32) ([]uuid.UUID, error)
	MenuGroupsForTables(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error)
	ScansTodayForTables(ctx context.Context, businessID uuid.UUID, ids []uuid.UUID, since time.Time) (map[uuid.UUID]int64, error)
	AreaInBusiness(ctx context.Context, businessID, areaID uuid.UUID) (bool, error)
	// BranchInBusiness / MenuGroupInBusiness: a referenced id must belong to THIS restaurant (QA: cross-tenant refs).
	BranchInBusiness(ctx context.Context, businessID, branchID uuid.UUID) (bool, error)
	MenuGroupInBusiness(ctx context.Context, businessID, groupID uuid.UUID) (bool, error)
	Update(ctx context.Context, p db.UpdateTableParams) (db.Table, error)
	SetStatus(ctx context.Context, businessID, id uuid.UUID, status string) error
	Delete(ctx context.Context, businessID, id uuid.UUID) error

	// QR tokens — one active token per table.
	CreateToken(ctx context.Context, token string, tableID, branchID, businessID uuid.UUID) error
	GetActiveToken(ctx context.Context, tableID uuid.UUID) (db.TableToken, bool, error)
	DeactivateTokens(ctx context.Context, tableID uuid.UUID) error
	// ActiveTokensForBusiness maps table id → its active QR code, for building the list's links in one read.
	ActiveTokensForBusiness(ctx context.Context, businessID uuid.UUID) (map[uuid.UUID]string, error)
	ResolveToken(ctx context.Context, token string) (db.TableToken, bool, error)

	// note-2 #42: the readable table link (slug).
	SlugTaken(ctx context.Context, slug string, excludeID uuid.UUID) (bool, error)
	TokenCodeTaken(ctx context.Context, token string) (bool, error)
	ResolveSlug(ctx context.Context, slug string) (db.ResolveTableSlugRow, bool, error)

	// menu-group assignment (replace-set).
	ClearMenuGroups(ctx context.Context, tableID uuid.UUID) error
	AssignMenuGroup(ctx context.Context, menuGroupID, tableID uuid.UUID) error
	ListMenuGroups(ctx context.Context, tableID uuid.UUID) ([]uuid.UUID, error)

	// scans.
	RecordScan(ctx context.Context, businessID, branchID, tableID uuid.UUID, uaClass string) error
	CountScansSince(ctx context.Context, tableID uuid.UUID, since time.Time) (int64, error)
	CountBusinessScansSince(ctx context.Context, businessID uuid.UUID, since time.Time) (int64, error)
}

// OccupancyLookup is the narrow cross-module read the table module depends on to show live table
// occupancy on the owner list, without importing the order module. The order module satisfies it
// (OpenSessionsForBusiness), adapted at the composition root. A table absent from the returned map
// is unoccupied. Optional: when nil (not wired), the list simply omits occupancy.
type OccupancyLookup interface {
	OpenSessionsForBusiness(ctx context.Context, businessID uuid.UUID) (map[uuid.UUID]Occupancy, error)
}

// Occupancy is the live-occupancy slice of a table the owner list shows. Mirror of
// order.TableOccupancy through the one-way seam.
type Occupancy struct {
	SessionID   uuid.UUID
	SeatedCount *int32
	OpenedAt    time.Time
}

// Resolver is the table module's narrow cross-module read seam: resolve a table by id within a
// business, for other modules (e.g. order's staff order-placement tenant guard). Module.Service
// satisfies it. Kept small on purpose; other modules depend on this, never on controllerService.
type Resolver interface {
	Get(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[TableView]
}

// controllerService is the surface the controllers call.
type controllerService interface {
	Create(ctx context.Context, businessID uuid.UUID, req CreateTableReq) httpx.ServiceResult[TableView]
	List(ctx context.Context, businessID uuid.UUID, f TableListFilter) httpx.ServiceResult[[]TableView]
	ListPage(ctx context.Context, businessID uuid.UUID, f TableListFilter, page, pageSize int32) httpx.ServiceResult[TablePageView]
	Bulk(ctx context.Context, businessID uuid.UUID, actor string, req BulkReq) httpx.ServiceResult[BulkResult]
	ListForBranch(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]TableView]
	Get(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[TableView]
	Update(ctx context.Context, businessID, id uuid.UUID, req UpdateTableReq) httpx.ServiceResult[TableView]
	Delete(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[struct{}]
	Pause(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[TableView]
	Resume(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[TableView]
	SetMenuGroups(ctx context.Context, businessID, id uuid.UUID, req SetMenuGroupsReq) httpx.ServiceResult[struct{}]
	QR(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[QRView]
	// CheckSlug says whether a candidate table link can be used (excludeID = the table keeping its own).
	CheckSlug(ctx context.Context, slug string, excludeID *uuid.UUID) httpx.ServiceResult[SlugCheckView]
	ScansToday(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[ScanCountView]

	// RecordScan is the public guest hit (resolves the token → table → records a scan). ok even when
	// the token is unknown (we never leak which tokens exist), but then records nothing.
	RecordScan(ctx context.Context, token, userAgent string) httpx.ServiceResult[struct{}]
}

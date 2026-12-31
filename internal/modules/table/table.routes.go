package table

import (
	"context"
	"log/slog"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"

	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root. Owner table management needs auth + manage-tables; the
// scan hit is PUBLIC (a guest opening a QR), rate-limited by the caller's middleware.
type Deps struct {
	Pool                *pgxpool.Pool
	RU                  *httpx.ResponseUtil
	Log                 *slog.Logger
	GuestBaseURL        string
	Principal           PrincipalFunc
	Auth                gin.HandlerFunc
	RequireManageTables gin.HandlerFunc
	RequireTakeOrders   gin.HandlerFunc // GAP 3: staff floor read of table labels
	ScanLimiter         gin.HandlerFunc // optional public-hit limiter
	Audit               audit.Writer    // optional: one audit entry per bulk action
	Occupancy           OccupancyLookup // optional: live occupancy overlay on the owner list (order module)
}

type Module struct {
	controller          *controller
	Service             controllerService
	auth                gin.HandlerFunc
	requireManageTables gin.HandlerFunc
	requireTakeOrders   gin.HandlerFunc
	scanLimiter         gin.HandlerFunc
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool), d.GuestBaseURL)
	if d.Audit != nil {
		svc = svc.WithAudit(d.Audit)
	}
	if d.Occupancy != nil {
		svc = svc.WithOccupancy(d.Occupancy)
	}
	return &Module{
		controller:          newController(svc, d.RU, d.Principal),
		Service:             svc,
		auth:                d.Auth,
		requireManageTables: d.RequireManageTables,
		requireTakeOrders:   d.RequireTakeOrders,
		scanLimiter:         d.ScanLimiter,
	}
}

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// Register mounts the table routes (RFC §10h owner tables & QR + the public scan hit).
func (m *Module) Register(r *gin.RouterGroup) {
	// owner tables & QR — auth + manage-tables.
	owner := r.Group("/owner/tables")
	owner.Use(m.auth, m.requireManageTables)
	{
		owner.GET("", cosmos.Require(catalogue.PermTableList), m.controller.list)
		owner.POST("", cosmos.Require(catalogue.PermTableCreate), m.controller.create)
		owner.GET("/:id", cosmos.Require(catalogue.PermTableView), m.controller.get)
		owner.PATCH("/:id", cosmos.Require(catalogue.PermTableUpdate), m.controller.update)
		owner.DELETE("/:id", cosmos.Require(catalogue.PermTableDelete), m.controller.del)
		owner.POST("/:id/pause", cosmos.Require(catalogue.PermTablePause), m.controller.pause)
		owner.POST("/:id/resume", cosmos.Require(catalogue.PermTableResume), m.controller.resume)
		owner.PATCH("/:id/menu-groups", cosmos.Require(catalogue.PermTableMenuGroupsSet), m.controller.setMenuGroups)
		owner.GET("/:id/qr", cosmos.Require(catalogue.PermTableQrView), m.controller.qr)
		owner.GET("/:id/scans", cosmos.Require(catalogue.PermTableScansView), m.controller.scans)
	}

	// note-2 #42: live availability of a candidate table link. Its own prefix (not /owner/tables/…) so
	// "slug-check" never collides with the /:id wildcard (gin forbids a static + param child there).
	// C-02 bulk actions. Own prefix for the same static-vs-/:id reason.
	bulk := r.Group("/owner/table-bulk")
	bulk.Use(m.auth, m.requireManageTables)
	bulk.POST("", cosmos.RequireAny(catalogue.PermTableBulkPause, catalogue.PermTableBulkResume, catalogue.PermTableBulkDelete, catalogue.PermTableBulkMoveArea, catalogue.PermTableBulkMenuGroups), m.controller.bulk)

	check := r.Group("/owner/table-slug-check")
	check.Use(m.auth, m.requireManageTables)
	check.GET("", cosmos.Require(catalogue.PermTableSlugCheck), m.controller.slugCheck)

	// GAP 3: staff-reachable table labels for a branch — the kitchen/waiter floor needs real names,
	// and the owner-only list above (manage-tables) didn't give floor staff access. take-orders gates
	// it (waiters/managers/kitchen have it); returns labels/areas/seats only, scoped to the branch.
	if m.requireTakeOrders != nil {
		staff := r.Group("/staff/branches/:branchId")
		staff.Use(m.auth, m.requireTakeOrders)
		staff.GET("/tables", cosmos.Require(catalogue.PermTableListBranch), m.controller.listForBranch)
	}

	// public scan hit — a guest opening a table QR. The guest app calls this once on load; the
	// token is the path param. No auth, no business scope.
	scan := r.Group("")
	if m.scanLimiter != nil {
		scan.Use(m.scanLimiter)
	}
	scan.POST("/t/:token/scan", cosmos.Capability("table-token"), m.controller.recordScan)
}

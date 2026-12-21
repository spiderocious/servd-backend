package business

import (
	"context"

	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/exportjob"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root (RFC §9e). The middleware (auth + the manage-branches
// permission gate) and the principal accessor are passed in so this module depends on neither gin
// internals nor the identity package directly.
type Deps struct {
	Pool      *pgxpool.Pool
	RU        *httpx.ResponseUtil
	Principal PrincipalFunc
	// Auth is the authenticator middleware (identity.Authenticator()); every owner route sits
	// behind it. RequireManage gates the mutating routes on the manage-branches permission.
	Auth          gin.HandlerFunc
	RequireManage gin.HandlerFunc
	// RequireOwner gates the danger-zone account deletion (gap c) — owner-only, stricter than
	// manage-branches. May be nil (then the delete route is omitted).
	RequireOwner gin.HandlerFunc
	// RequireViewReports gates the owner audit-log read (#14) — the same permission reports use, so
	// a role with reporting access can see the oversight log. May be nil (then the route is omitted).
	RequireViewReports gin.HandlerFunc
	// Audit is the owner audit read model (#14). May be nil (then the audit route is omitted).
	Audit audit.Reader
	// Export is the shared async-export engine (internal/platform/exportjob). The business module
	// registers itself as the "audit" producer on it (see Renderer, called by the composition root)
	// and the controller drives it for the audit-log PDF export (note-01 #11). May be nil (then the
	// export routes return "unavailable"). The audit-export routes are mounted only when both Export
	// and the audit read model + view-reports gate are wired.
	Export *exportjob.Service
}

// Module is the assembled business feature.
type Module struct {
	Service     Service
	svc         *service
	controller  *controller
	repo        Repository
	auth        gin.HandlerFunc
	manage      gin.HandlerFunc
	owner       gin.HandlerFunc
	viewReports gin.HandlerFunc
	audit       audit.Reader
	export      *exportjob.Service
}

// New assembles repo → service → controller.
func New(d Deps) *Module {
	repo := NewRepo(d.Pool)
	svc := NewService(repo, d.Audit)
	return &Module{
		Service:     svc,
		svc:         svc,
		controller:  newController(svc, d.Export, d.RU, d.Principal),
		repo:        repo,
		auth:        d.Auth,
		manage:      d.RequireManage,
		owner:       d.RequireOwner,
		viewReports: d.RequireViewReports,
		audit:       d.Audit,
		export:      d.Export,
	}
}

// Renderer returns the audit export renderer so the composition root can register it on the shared
// export engine: engine.Register(business.ProducerKey, businessMod.Renderer()).
func (m *Module) Renderer() exportjob.Renderer { return NewRenderer(m.svc) }

// Init asserts the module's message keys are registered. Schema is owned by migrations.
func (m *Module) Init(ctx context.Context) error {
	return messages.MustHave(requiredMessageKeys()...)
}

// Register mounts the owner-facing business routes (RFC §3c route map). Reads need auth; mutations
// need auth + the manage-branches permission.
func (m *Module) Register(r *gin.RouterGroup) {
	g := r.Group("/owner/business")
	g.Use(m.auth)
	{
		g.GET("/profile", m.controller.getProfile)
		g.PATCH("/profile", m.manage, m.controller.updateProfile)

		g.GET("/branches", m.controller.listBranches)
		g.POST("/branches", m.manage, m.controller.createBranch)
		g.PATCH("/branches/:branchId", m.manage, m.controller.updateBranch)

		g.GET("/branches/:branchId/areas", m.controller.listAreas)
		g.POST("/areas", m.manage, m.controller.createArea)

		g.GET("/branches/:branchId/devices", m.controller.listDevices)
		g.POST("/devices", m.manage, m.controller.createDevice)
		g.PATCH("/devices/:deviceId/lock", m.manage, m.controller.setDeviceLocked)

		g.GET("/settings", m.controller.getSettings)
		g.PUT("/settings", m.manage, m.controller.updateSettings)

		// Danger zone (gap c): soft-delete the whole restaurant account. Owner-only (stricter than
		// manage-branches); confirm-by-name is enforced in the service. Mounted only when the owner
		// gate is wired, so this destructive route can never fall back to a weaker gate.
		if m.owner != nil {
			g.DELETE("", m.owner, m.controller.deleteAccount)
		}
	}

	// Owner audit log (#14) — sits at /owner/audit (not under /owner/business), auth + view-reports.
	// Business-scoped to the caller's own business in the service. Mounted only when wired.
	if m.audit != nil && m.viewReports != nil {
		r.GET("/owner/audit", m.auth, m.viewReports, m.controller.listAudit)

		// Audit-log PDF export (note-01 #11) via the shared export engine: POST enqueues a render, GET
		// polls/lists. Same auth + view-reports gate as the read. Mounted only when the engine is wired.
		if m.export != nil {
			r.POST("/owner/audit/export", m.auth, m.viewReports, m.controller.requestAuditExport)
			r.GET("/owner/audit/exports", m.auth, m.viewReports, m.controller.listAuditExports)
			r.GET("/owner/audit/exports/:id", m.auth, m.viewReports, m.controller.getAuditExport)
			r.POST("/owner/audit/exports/:id/cancel", m.auth, m.viewReports, m.controller.cancelAuditExport)
		}
	}

	// Onboarding / setup-progress (#28) — the dashboard setup card. Owner-level (auth only — it's
	// the caller's own dashboard, no special permission). GET reads derived progress; POST dismisses.
	ob := r.Group("/owner/onboarding")
	ob.Use(m.auth)
	{
		ob.GET("", m.controller.getOnboarding)
		ob.POST("/dismiss", m.controller.dismissOnboarding)
	}
}

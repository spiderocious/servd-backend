package business

import (
	"context"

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
}

// Module is the assembled business feature.
type Module struct {
	Service    Service
	controller *controller
	repo       Repository
	auth       gin.HandlerFunc
	manage     gin.HandlerFunc
}

// New assembles repo → service → controller.
func New(d Deps) *Module {
	repo := NewRepo(d.Pool)
	svc := NewService(repo)
	return &Module{
		Service:    svc,
		controller: newController(svc, d.RU, d.Principal),
		repo:       repo,
		auth:       d.Auth,
		manage:     d.RequireManage,
	}
}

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
	}
}

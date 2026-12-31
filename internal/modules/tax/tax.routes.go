package tax

import (
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"context"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root. Auth + owner gate for the rule CRUD; principal bridges
// to identity without importing it.
type Deps struct {
	Pool         *pgxpool.Pool
	RU           *httpx.ResponseUtil
	Currency     string
	Principal    PrincipalFunc
	Auth         gin.HandlerFunc
	RequireOwner gin.HandlerFunc
}

// Module is the assembled tax feature. Its Service is the seam the order module uses.
type Module struct {
	Service      Service
	controller   *controller
	repo         Repository
	auth         gin.HandlerFunc
	requireOwner gin.HandlerFunc
}

func New(d Deps) *Module {
	repo := NewRepo(d.Pool)
	svc := NewService(repo, d.Currency)
	return &Module{
		Service:      svc,
		controller:   newController(svc, d.RU, d.Principal),
		repo:         repo,
		auth:         d.Auth,
		requireOwner: d.RequireOwner,
	}
}

func (m *Module) Init(ctx context.Context) error {
	return messages.MustHave(requiredMessageKeys()...)
}

// Register mounts the owner tax routes (RFC §10 /owner/taxes). All are owner-gated.
func (m *Module) Register(r *gin.RouterGroup) {
	g := r.Group("/owner/taxes")
	g.Use(m.auth, m.requireOwner)
	{
		g.GET("", cosmos.Require(catalogue.PermTaxList), m.controller.listRules)
		g.POST("", cosmos.Require(catalogue.PermTaxCreate), m.controller.createRule)
		g.PATCH("/:id", cosmos.Require(catalogue.PermTaxUpdate), m.controller.updateRule)
		g.DELETE("/:id", cosmos.Require(catalogue.PermTaxDelete), m.controller.removeRule)
		g.POST("/preview", cosmos.Require(catalogue.PermTaxPreview), m.controller.preview)
	}
}

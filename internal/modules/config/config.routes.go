package config

import (
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"context"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
)

// Deps are injected by the composition root. Auth + the manage-staff/owner gate for the admin
// call-reason routes are passed in; the principal accessor bridges to identity without an import.
type Deps struct {
	Pool         *pgxpool.Pool
	Redis        *goredis.Client
	RU           *httpx.ResponseUtil
	BaseCurrency string
	Principal    PrincipalFunc
	// Auth guards the owner call-reason CRUD; OptionalAuth attaches a principal when a token is
	// present but never rejects (so /ref/call-reasons works for both guests and staff).
	Auth         gin.HandlerFunc
	OptionalAuth gin.HandlerFunc
	RequireOwner gin.HandlerFunc
}

// Module is the assembled config/reference-data feature.
type Module struct {
	Service      Service
	controller   *controller
	repo         Repository
	auth         gin.HandlerFunc
	optionalAuth gin.HandlerFunc
	requireOwner gin.HandlerFunc
}

func New(d Deps) *Module {
	repo := NewRepo(d.Pool)
	svc := NewService(repo, d.Redis, d.BaseCurrency)
	return &Module{
		Service:      svc,
		controller:   newController(svc, d.RU, d.Principal),
		repo:         repo,
		auth:         d.Auth,
		optionalAuth: d.OptionalAuth,
		requireOwner: d.RequireOwner,
	}
}

func (m *Module) Init(ctx context.Context) error {
	return messages.MustHave(requiredMessageKeys()...)
}

// Register mounts the config routes (RFC §10). The read endpoints are public (money + boot +
// ref data); call-reasons attaches an optional principal so an authenticated business sees its own
// set; the admin CRUD sits behind auth + owner.
func (m *Module) Register(r *gin.RouterGroup) {
	cfg := r.Group("/config")
	{
		cfg.GET("/rates", cosmos.Public(), m.controller.rates)
		cfg.GET("/public", cosmos.Public(), m.controller.public)
		cfg.GET("/ref", cosmos.Public(), m.controller.refData)
	}

	ref := r.Group("/ref")
	ref.Use(m.optionalAuth)
	ref.GET("/call-reasons", cosmos.Public(), m.controller.callReasons)

	owner := r.Group("/owner/call-reasons")
	owner.Use(m.auth, m.requireOwner)
	{
		owner.POST("", cosmos.Require(catalogue.PermOrgCallReasonsManage), m.controller.createReason)
		owner.PATCH("/:id", cosmos.Require(catalogue.PermOrgCallReasonsManage), m.controller.updateReason)
		owner.DELETE("/:id", cosmos.Require(catalogue.PermOrgCallReasonsManage), m.controller.removeReason)
	}
}

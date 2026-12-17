package payout

import (
	"context"
	"log/slog"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root. Payouts are OWNER-ONLY (RFC §6h — the owner requests
// and a manager approves; in this model the owner holds manager authority). The bank list is public
// reference data the payout-setup UI reads.
type Deps struct {
	Pool         *pgxpool.Pool
	RU           *httpx.ResponseUtil
	Log          *slog.Logger
	Provider     Provider
	Balances     Balances
	Banks        Banks
	Principal    PrincipalFunc
	Auth         gin.HandlerFunc
	RequireOwner gin.HandlerFunc
	// RequireActive blocks a suspended business from the money-moving routes even with a still-valid
	// access token minted before suspension (BUG-08). Optional — a nil gate is a no-op (tests).
	RequireActive gin.HandlerFunc
}

type Module struct {
	controller    *controller
	Service       Service // exported: the worker executor seam (RunApproved + VerifyProcessing)
	svc           *service
	auth          gin.HandlerFunc
	requireOwner  gin.HandlerFunc
	requireActive gin.HandlerFunc
}

func New(d Deps) *Module {
	banks := d.Banks
	if banks == nil {
		banks = StaticBanks{}
	}
	svc := NewService(NewRepo(d.Pool), d.Provider, d.Balances, banks, d.Log)
	return &Module{
		controller:    newController(svc, d.RU, d.Principal),
		Service:       svc,
		svc:           svc,
		auth:          d.Auth,
		requireOwner:  d.RequireOwner,
		requireActive: d.RequireActive,
	}
}

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// Register mounts the payout routes (RFC §10 owner payouts + §6h bank reference).
func (m *Module) Register(r *gin.RouterGroup) {
	// public bank list for the payout-account form.
	r.GET("/ref/banks", m.controller.banks)

	// owner billing/payouts namespace — auth + owner audience. Accounts + balance live under their
	// own path prefixes so no static segment collides with the payouts :id wildcard (gin/httprouter
	// forbids a static child and a param child at the same position).
	owner := r.Group("/owner")
	owner.Use(m.auth, m.requireOwner)
	if m.requireActive != nil {
		owner.Use(m.requireActive) // BUG-08: a suspended tenant can't request/approve payouts
	}
	{
		// the payouts collection
		owner.GET("/payouts", m.controller.listPayouts)
		owner.POST("/payouts", m.controller.request)
		owner.GET("/payouts/:id", m.controller.getPayout)
		owner.POST("/payouts/:id/approve", m.controller.approve)
		owner.POST("/payouts/:id/reject", m.controller.reject)

		// available balance (RFC §6d.iv)
		owner.GET("/payout-balance", m.controller.balance)

		// payout accounts
		owner.GET("/payout-accounts", m.controller.listAccounts)
		owner.POST("/payout-accounts", m.controller.addAccount)
		owner.PATCH("/payout-accounts/:id/default", m.controller.setDefaultAccount)
		// name-enquiry lives under its own prefix so 'resolve' doesn't collide with the :id wildcard.
		owner.POST("/resolve-account", m.controller.resolve)
	}
}

package wallet

import (
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"context"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/pinref"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"log/slog"
)

// Deps are injected by the composition root. The admin money console is gated by the admin module's
// auth + the admin:money permission; the owner Finance read is gated by the owner authenticator. The
// middlewares + the owner principal are injected so the wallet module imports neither identity nor admin.
type Deps struct {
	Pool     *pgxpool.Pool
	RU       *httpx.ResponseUtil
	Currency string
	Log      *slog.Logger

	// admin money console (aud:admin + admin:money)
	AdminAuth         gin.HandlerFunc
	RequireAdminMoney gin.HandlerFunc

	// owner Finance read
	OwnerAuth      gin.HandlerFunc
	// RequireOwner gates the owner Finance routes on the owner audience (F-025). Fail-closed: when nil the
	// owner routes are NOT mounted, so a missing wire can never expose balances to a staff token.
	RequireOwner   gin.HandlerFunc
	OwnerPrincipal OwnerPrincipalFunc

	// PinGuard returns the PIN-reference middleware for a purpose (payout module's pinref guard); nil ⇒ none.
	PinGuard func(purpose string) gin.HandlerFunc
	// HasPin reports whether the business has set a payout PIN (enabling auto-payout requires one).
	HasPin func(ctx context.Context, businessID string) (bool, error)
}

// Module is the assembled wallet HTTP feature. The posting engine + Reader are separate seams the
// money modules use directly (wallet.Post / wallet.NewReader); this module is the read/admin surface.
type Module struct {
	Service           Service
	controller        *controller
	adminAuth         gin.HandlerFunc
	requireAdminMoney gin.HandlerFunc
	ownerAuth         gin.HandlerFunc
	requireOwner      gin.HandlerFunc
	pinGuard          func(purpose string) gin.HandlerFunc
}

func New(d Deps) *Module {
	svc := NewService(d.Pool, money.Currency(d.Currency), d.Log)
	return &Module{
		Service:           svc,
		controller:        newController(svc, d.RU, d.OwnerPrincipal).withHasPin(d.HasPin),
		pinGuard:          d.PinGuard,
		adminAuth:         d.AdminAuth,
		requireAdminMoney: d.RequireAdminMoney,
		ownerAuth:         d.OwnerAuth,
		requireOwner:      d.RequireOwner,
	}
}

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// Register mounts the admin money console + the owner Finance wallet read (sprint 015 §9/§10).
func (m *Module) Register(r *gin.RouterGroup) {
	// ---- admin money console (aud:admin + admin:money) ----
	admin := r.Group("/admin/money")
	admin.Use(m.adminAuth, m.requireAdminMoney)
	{
		admin.GET("/overview",  cosmos.Require(catalogue.PermAdminMoneyOverview),m.controller.platformOverview)
		admin.POST("/top-up",  cosmos.Require(catalogue.PermAdminMoneyTopUp),m.controller.topUp)
		// The per-wallet routes live under /wallets/:accountNo so the :accountNo param child never
		// collides with the static "overview"/"top-up" children (gin/httprouter forbids a static and a
		// param child at the same path position).
		admin.GET("/wallets/:accountNo",  cosmos.Require(catalogue.PermAdminMoneyOverview),m.controller.walletDetail)
		admin.POST("/wallets/:accountNo/freeze",  cosmos.Require(catalogue.PermAdminMoneyFreeze),m.controller.freeze)
	}

	// ---- owner Finance: the restaurant's wallets ----
	// Owner Finance routes: login + owner audience (F-025: the wallet module's principal accessor accepted ANY
	// logged-in token, so a kitchen token could read balances and change automatic payouts). Fail-closed.
	if m.requireOwner == nil {
		return
	}
	owner := r.Group("/owner")
	owner.Use(m.ownerAuth, m.requireOwner)
	{
		owner.GET("/wallets", cosmos.Require(catalogue.PermFinanceBalanceView), m.controller.ownerWallets)
		// Automatic payouts (sprint 015 §6/§8a): read + toggle scheme.auto_payout on the available wallet.
		owner.GET("/auto-payout", cosmos.Require(catalogue.PermFinanceAutoPayoutView), m.controller.ownerAutoPayout)
		if m.pinGuard != nil {
			// Changing where/when/how much money leaves automatically needs a fresh PIN reference.
			owner.PUT("/auto-payout", cosmos.Require(catalogue.PermFinanceAutoPayoutEdit), m.pinGuard(pinref.PurposeAutoSettings), m.controller.setOwnerAutoPayout)
		} else {
			owner.PUT("/auto-payout", cosmos.Require(catalogue.PermFinanceAutoPayoutEdit), m.controller.setOwnerAutoPayout)
		}
	}
}

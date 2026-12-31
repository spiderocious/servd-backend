package admin

import (
	"context"
	"log/slog"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/access"
	"servd/backend/internal/cosmos/catalogue"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root. The admin console is a SEPARATE audience (aud:admin):
// it has its own authenticator (built here from the shared Issuer) and its own permission
// namespace. It reuses the OTP store, email provider, provider registry, config store, and the
// payment/payout domain services through narrow seams — admin never posts to the ledger directly.
type Deps struct {
	Pool      *pgxpool.Pool
	RU        *httpx.ResponseUtil
	Log       *slog.Logger
	Issuer    *auth.Issuer
	Tokens    Tokens
	OTP       Challenge
	Sender    Sender
	OTPQueue  OTPQueue // optional: async OTP delivery
	Providers Providers
	Flags     Flags
	Money     MoneyOps
	Audit     AuditLog

	// BootstrapEmail/Name upsert an initial super_admin at Init (env-provided; may be empty).
	BootstrapEmail string
	BootstrapName  string

	// LoginLimiter guards the public login endpoints (brute-force defence). Optional.
	LoginLimiter gin.HandlerFunc
}

type Module struct {
	controller *controller
	svc        *service
	ru         *httpx.ResponseUtil
	issuer     *auth.Issuer
	bootEmail  string
	bootName   string
	limiter    gin.HandlerFunc
	roleSets   *roleSetCache // operator role -> resolved Cosmos set, refreshed every few seconds
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool), d.Tokens, d.OTP, d.Sender, d.Providers, d.Flags, d.Money, d.Audit, d.Log)
	svc.queue = d.OTPQueue
	mod := &Module{
		controller: newController(svc, d.RU),
		svc:        svc,
		ru:         d.RU,
		issuer:     d.Issuer,
		bootEmail:  d.BootstrapEmail,
		bootName:   d.BootstrapName,
		limiter:    d.LoginLimiter,
	}
	mod.roleSets = newRoleSetCache(func(ctx context.Context, role string) access.Set {
		perms, _ := svc.rolePerms(ctx, role)
		return access.Resolve(access.Assignment{Roles: [][]catalogue.Perm{perms}}, access.ResolveOpts{})
	})
	return mod
}

// Init asserts the module's messages are registered and seeds the bootstrap super_admin (idempotent).
func (m *Module) Init(ctx context.Context) error {
	if err := messages.MustHave(requiredMessageKeys()...); err != nil {
		return err
	}
	if err := m.svc.EnsureOperatorRoles(ctx); err != nil {
		return err
	}
	return m.svc.EnsureBootstrap(ctx, m.bootEmail, m.bootName)
}

// Register mounts the admin routes (RFC §7). Public login under /admin/auth; everything else gated
// by the admin authenticator + the relevant admin permission.
func (m *Module) Register(r *gin.RouterGroup) {
	g := r.Group("/admin")

	// public login (OTP). Rate-limited when a limiter is supplied.
	authg := g.Group("/auth")
	if m.limiter != nil {
		authg.Use(m.limiter)
	}
	authg.POST("/login", cosmos.Public(), m.controller.loginStart)
	authg.POST("/verify", cosmos.Public(), m.controller.loginVerify)

	// authenticated console (aud:admin)
	in := g.Group("")
	in.Use(m.Authenticator())
	{
		in.GET("/me", cosmos.Self(), m.controller.me)

		// config + flags (§7b) — admin:config
		in.GET("/config", cosmos.Require(catalogue.PermAdminConfigView), m.controller.listConfig)
		in.PUT("/config", cosmos.Require(catalogue.PermAdminConfigEdit), m.controller.setConfig)

		// provider switching (§7c) — admin:providers
		in.GET("/providers", cosmos.Require(catalogue.PermAdminProvidersView), m.controller.listProviders)
		in.PUT("/providers", cosmos.Require(catalogue.PermAdminProvidersSwitch), m.controller.switchProvider)

		// businesses console (§7d.i) — admin:businesses
		in.GET("/businesses", cosmos.Require(catalogue.PermAdminBusinessesList), m.controller.listBusinesses)
		in.GET("/businesses/:id", cosmos.Require(catalogue.PermAdminBusinessesView), m.controller.getBusiness)
		in.POST("/businesses/:id/suspend", cosmos.Require(catalogue.PermAdminBusinessesSuspend), m.controller.suspendBusiness)
		in.POST("/businesses/:id/reactivate", cosmos.Require(catalogue.PermAdminBusinessesReactivate), m.controller.reactivateBusiness)

		// money ops (§7d.iii) — admin:money
		in.POST("/money/refund", cosmos.Require(catalogue.PermAdminMoneyRefund), m.controller.issueRefund)
		in.POST("/money/payout-retry", cosmos.Require(catalogue.PermAdminMoneyPayoutRetry), m.controller.retryPayout)

		// dashboards + trace-a-code (§7e) — admin:dashboards
		in.GET("/ops/dashboard", cosmos.Require(catalogue.PermAdminOpsDashboard), m.controller.dashboard)
		in.GET("/codes", cosmos.Require(catalogue.PermAdminCodesList), m.controller.listCodes)
		in.GET("/codes/:code", cosmos.Require(catalogue.PermAdminCodesTrace), m.controller.traceCode)
		in.GET("/audit", cosmos.Require(catalogue.PermAdminAuditList), m.controller.listAudit)

		// operators — super_admin only (admin:users holds the full set; only super has it here).
		in.GET("/operators", cosmos.Require(catalogue.PermAdminOperatorsList), m.controller.listAdmins)
		in.POST("/operators", cosmos.Require(catalogue.PermAdminOperatorsInvite), m.controller.createAdmin)
		// operator roles (sprint 022 D22-26): editable like restaurant roles
		in.GET("/roles", cosmos.Require(catalogue.PermAdminRolesList), m.controller.listRoles)
		in.POST("/roles", cosmos.Require(catalogue.PermAdminRolesCreate), m.controller.createRole)
		in.PATCH("/roles/:key", cosmos.Require(catalogue.PermAdminRolesUpdate), m.controller.updateRole)
		in.POST("/roles/:key/reset", cosmos.Require(catalogue.PermAdminRolesUpdate), m.controller.resetRole)
		in.PATCH("/operators/:id", cosmos.Require(catalogue.PermAdminOperatorsUpdate), m.controller.updateAdmin)
	}
}

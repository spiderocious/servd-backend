package admin

import (
	"context"
	"log/slog"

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
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool), d.Tokens, d.OTP, d.Sender, d.Providers, d.Flags, d.Money, d.Audit, d.Log)
	svc.queue = d.OTPQueue
	return &Module{
		controller: newController(svc, d.RU),
		svc:        svc,
		ru:         d.RU,
		issuer:     d.Issuer,
		bootEmail:  d.BootstrapEmail,
		bootName:   d.BootstrapName,
		limiter:    d.LoginLimiter,
	}
}

// Init asserts the module's messages are registered and seeds the bootstrap super_admin (idempotent).
func (m *Module) Init(ctx context.Context) error {
	if err := messages.MustHave(requiredMessageKeys()...); err != nil {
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
	authg.POST("/login", m.controller.loginStart)
	authg.POST("/verify", m.controller.loginVerify)

	// authenticated console (aud:admin)
	in := g.Group("")
	in.Use(m.Authenticator())
	{
		in.GET("/me", m.controller.me)

		// config + flags (§7b) — admin:config
		in.GET("/config", m.RequirePerm(auth.AdminPermConfig), m.controller.listConfig)
		in.PUT("/config", m.RequirePerm(auth.AdminPermConfig), m.controller.setConfig)

		// provider switching (§7c) — admin:providers
		in.GET("/providers", m.RequirePerm(auth.AdminPermProviders), m.controller.listProviders)
		in.PUT("/providers", m.RequirePerm(auth.AdminPermProviders), m.controller.switchProvider)

		// businesses console (§7d.i) — admin:businesses
		in.GET("/businesses", m.RequirePerm(auth.AdminPermBusinesses), m.controller.listBusinesses)
		in.GET("/businesses/:id", m.RequirePerm(auth.AdminPermBusinesses), m.controller.getBusiness)
		in.POST("/businesses/:id/suspend", m.RequirePerm(auth.AdminPermBusinesses), m.controller.suspendBusiness)
		in.POST("/businesses/:id/reactivate", m.RequirePerm(auth.AdminPermBusinesses), m.controller.reactivateBusiness)

		// money ops (§7d.iii) — admin:money
		in.POST("/money/refund", m.RequirePerm(auth.AdminPermMoney), m.controller.issueRefund)
		in.POST("/money/payout-retry", m.RequirePerm(auth.AdminPermMoney), m.controller.retryPayout)

		// dashboards + trace-a-code (§7e) — admin:dashboards
		in.GET("/ops/dashboard", m.RequirePerm(auth.AdminPermDashboards), m.controller.dashboard)
		in.GET("/codes", m.RequirePerm(auth.AdminPermDashboards), m.controller.listCodes)
		in.GET("/codes/:code", m.RequirePerm(auth.AdminPermDashboards), m.controller.traceCode)
		in.GET("/audit", m.RequirePerm(auth.AdminPermDashboards), m.controller.listAudit)

		// operators — super_admin only (admin:users holds the full set; only super has it here).
		in.GET("/operators", m.RequirePerm(auth.AdminPermUsers), m.controller.listAdmins)
		in.POST("/operators", m.RequirePerm(auth.AdminPermUsers), m.controller.createAdmin)
		in.PATCH("/operators/:id", m.RequirePerm(auth.AdminPermUsers), m.controller.updateAdmin)
	}
}

package partner

import (
	"context"
	"log/slog"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
)

// Deps are injected by the composition root.
type Deps struct {
	RU     *httpx.ResponseUtil
	Log    *slog.Logger
	Issuer *auth.Issuer // verifies aud:partner tokens (the module owns its own authenticator)

	Service       controllerService
	PayoutService payoutControllerService
	Sessions      SessionChecker // checks a bearer's session is not revoked (signed-in-devices sign-out)

	// middleware supplied from outside (admin side reuses the admin module's gates)
	AuthAdmin    gin.HandlerFunc // authenticate an aud:admin token (for the config routes)
	RequireAdmin gin.HandlerFunc // admin:config permission
	LoginLimiter gin.HandlerFunc // optional limiter on the public sign-up/login routes
}

type Module struct {
	controller   *controller
	ru           *httpx.ResponseUtil
	issuer       *auth.Issuer
	Service      controllerService
	sessions     SessionChecker
	authAdmin    gin.HandlerFunc
	requireAdmin gin.HandlerFunc
	loginLimiter gin.HandlerFunc
}

func New(d Deps) *Module {
	m := &Module{
		ru:           d.RU,
		issuer:       d.Issuer,
		Service:      d.Service,
		sessions:     d.Sessions,
		authAdmin:    d.AuthAdmin,
		requireAdmin: d.RequireAdmin,
		loginLimiter: d.LoginLimiter,
	}
	m.controller = newController(d.Service, d.PayoutService, d.RU, currentPartnerID)
	return m
}

func (m *Module) Init(ctx context.Context) error {
	registerMessages()
	registerPayoutMessages()
	registerSecurityMessages()
	keys := append(requiredMessageKeys(), requiredPayoutMessageKeys()...)
	keys = append(keys, requiredSecurityMessageKeys()...)
	return messages.MustHave(keys...)
}

// Register mounts the partner routes (sprint 019 F2).
func (m *Module) Register(r *gin.RouterGroup) {
	// public: sign-up + login (email → OTP). Rate-limited.
	pub := r.Group("/partner")
	if m.loginLimiter != nil {
		pub.Use(m.loginLimiter)
	}
	{
		pub.POST("/signup", m.controller.signUp)
		pub.POST("/login/start", m.controller.requestOTP)
		pub.POST("/login/verify", m.controller.verifyOTP)
	}

	// authed: the partner's own dashboard + profile (aud:partner).
	me := r.Group("/partner")
	me.Use(m.authenticator())
	{
		me.GET("/me", m.controller.getMe)
		me.GET("/dashboard", m.controller.dashboard)
		me.PATCH("/profile", m.controller.updateProfile)
		me.PUT("/logo", m.controller.setLogo)
		me.POST("/close", m.controller.closeAccount)

		// Settings → Security: 2FA (TOTP), login alerts, signed-in devices.
		me.GET("/security", m.controller.securityStatus)
		me.POST("/security/2fa/enrol", m.controller.enrolTotp)
		me.POST("/security/2fa/verify", m.controller.verifyTotp)
		me.POST("/security/2fa/disable", m.controller.disableTotp)
		me.PUT("/security/login-alerts", m.controller.setLoginAlerts)
		me.GET("/security/devices", m.controller.listDevices)
		me.DELETE("/security/devices/:id", m.controller.signOutDevice)
		me.POST("/security/devices/sign-out-others", m.controller.signOutOtherDevices)

		// payouts (same rails as business: accounts, PIN, request → transfer).
		me.GET("/payout-balance", m.controller.payoutBalance)
		me.GET("/payouts", m.controller.listPayouts)
		me.POST("/payouts", m.controller.requestPayout)
		me.GET("/payout-accounts", m.controller.listAccounts)
		me.POST("/payout-accounts", m.controller.addAccount)
		me.PATCH("/payout-accounts/:id/default", m.controller.setDefaultAccount)
		me.POST("/resolve-account", m.controller.resolveAccount)
		me.GET("/payout-pin", m.controller.pinStatus)
		me.PUT("/payout-pin", m.controller.setPin)
		me.GET("/auto-payout", m.controller.getAutoPayout)
		me.PUT("/auto-payout", m.controller.setAutoPayout)
	}

	// admin: the accrual policy (aud:admin + admin:config).
	admin := r.Group("/admin/partner-config")
	admin.Use(m.authAdmin)
	if m.requireAdmin != nil {
		admin.Use(m.requireAdmin)
	}
	{
		admin.GET("", m.controller.getConfig)
		admin.PUT("", m.controller.setConfig)
	}
}

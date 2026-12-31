package partner

import (
	"context"
	"log/slog"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"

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
		pub.POST("/signup", cosmos.Public(), m.controller.signUp)
		pub.POST("/login/start", cosmos.Public(), m.controller.requestOTP)
		pub.POST("/login/verify", cosmos.Public(), m.controller.verifyOTP)
	}

	// authed: the partner's own dashboard + profile (aud:partner).
	me := r.Group("/partner")
	me.Use(m.authenticator())
	{
		me.GET("/me", cosmos.Require(catalogue.PermPartnerMeView), m.controller.getMe)
		me.GET("/dashboard", cosmos.Require(catalogue.PermPartnerDashboardView), m.controller.dashboard)
		me.PATCH("/profile", cosmos.Require(catalogue.PermPartnerProfileEdit), m.controller.updateProfile)
		me.PUT("/logo", cosmos.Require(catalogue.PermPartnerLogoSet), m.controller.setLogo)
		me.POST("/close", cosmos.Require(catalogue.PermPartnerAccountClose), m.controller.closeAccount)

		// Settings → Security: 2FA (TOTP), login alerts, signed-in devices.
		me.GET("/security", cosmos.Require(catalogue.PermPartnerSecurityView), m.controller.securityStatus)
		me.POST("/security/2fa/enrol", cosmos.Require(catalogue.PermPartner2faManage), m.controller.enrolTotp)
		me.POST("/security/2fa/verify", cosmos.Require(catalogue.PermPartner2faManage), m.controller.verifyTotp)
		me.POST("/security/2fa/disable", cosmos.Require(catalogue.PermPartner2faManage), m.controller.disableTotp)
		me.PUT("/security/login-alerts", cosmos.Require(catalogue.PermPartnerLoginAlertsSet), m.controller.setLoginAlerts)
		me.GET("/security/devices", cosmos.Require(catalogue.PermPartnerDevicesManage), m.controller.listDevices)
		me.DELETE("/security/devices/:id", cosmos.Require(catalogue.PermPartnerDevicesManage), m.controller.signOutDevice)
		me.POST("/security/devices/sign-out-others", cosmos.Require(catalogue.PermPartnerDevicesManage), m.controller.signOutOtherDevices)

		// payouts (same rails as business: accounts, PIN, request → transfer).
		me.GET("/payout-balance", cosmos.Require(catalogue.PermPartnerPayoutsView), m.controller.payoutBalance)
		me.GET("/payouts", cosmos.Require(catalogue.PermPartnerPayoutsView), m.controller.listPayouts)
		me.POST("/payouts", cosmos.Require(catalogue.PermPartnerPayoutsRequest), m.controller.requestPayout)
		me.GET("/payout-accounts", cosmos.Require(catalogue.PermPartnerAccountsManage), m.controller.listAccounts)
		me.POST("/payout-accounts", cosmos.Require(catalogue.PermPartnerAccountsManage), m.controller.addAccount)
		me.PATCH("/payout-accounts/:id/default", cosmos.Require(catalogue.PermPartnerAccountsManage), m.controller.setDefaultAccount)
		me.POST("/resolve-account", cosmos.Require(catalogue.PermPartnerAccountsManage), m.controller.resolveAccount)
		me.GET("/payout-pin", cosmos.Require(catalogue.PermPartnerPinManage), m.controller.pinStatus)
		me.PUT("/payout-pin", cosmos.Require(catalogue.PermPartnerPinManage), m.controller.setPin)
		me.GET("/auto-payout", cosmos.Require(catalogue.PermPartnerAutoPayoutManage), m.controller.getAutoPayout)
		me.PUT("/auto-payout", cosmos.Require(catalogue.PermPartnerAutoPayoutManage), m.controller.setAutoPayout)
	}

	// admin: the accrual policy (aud:admin + admin:config).
	admin := r.Group("/admin/partner-config")
	admin.Use(m.authAdmin)
	if m.requireAdmin != nil {
		admin.Use(m.requireAdmin)
	}
	{
		admin.GET("", cosmos.Require(catalogue.PermAdminPartnerConfigView), m.controller.getConfig)
		admin.PUT("", cosmos.Require(catalogue.PermAdminPartnerConfigEdit), m.controller.setConfig)
	}
}

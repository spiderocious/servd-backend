package identity

import (
	"context"
	"log/slog"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/geoip"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"
	"servd/backend/internal/platform/providers"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are what the composition root injects (RFC §9e). The module names interfaces/primitives,
// never concrete providers — provider selection is global, resolved at call time through Registry.
type Deps struct {
	Pool      *pgxpool.Pool
	RU        *httpx.ResponseUtil
	Issuer    *auth.Issuer
	OTP       otpStore         // *auth.OTPStore
	Providers providerResolver // *providers.Registry
	Currency  string           // platform default currency for new businesses
	Log       *slog.Logger
	// TrustedProxyCount is how many reverse-proxy hops sit in front of the app, so the login path can
	// resolve the real client IP (owner gap d) with the same spoof-resistant rule as the rate limiter.
	TrustedProxyCount int
	// GeoIP resolves a login IP to a location for the signed-in-devices list. Optional; nil ⇒ no-op
	// (locations stay null). Never blocks login.
	GeoIP geoip.Resolver
	// AuthCodes is the cross-app login-handoff code store (sprint 011). nil ⇒ /auth/authorize and
	// /auth/exchange fail closed (the handoff is simply not configured on this deploy).
	AuthCodes authCodeStore // *auth.AuthCodeStore
	// AuthRedirectAllowedOrigins is the allow-list of app origins an auth code may redirect to (§3).
	// Empty ⇒ every authorize is rejected (fail closed).
	AuthRedirectAllowedOrigins []string
	// OTPQueue, when set, delivers OTP emails asynchronously (outbox → worker, with retry). nil ⇒ the
	// request sends inline through Providers.
	OTPQueue otpQueue
}

// Module is the assembled identity feature. Built once at startup. It exposes Service (the
// cross-module seam) and the auth middleware factories (Authenticator/RequirePerm/…).
type Module struct {
	Service    Service
	controller *controller
	repo       Repository
	ru         *httpx.ResponseUtil
	issuer     *auth.Issuer
	log        *slog.Logger
}

// New assembles repo → service → controller from dependencies (constructor injection).
func New(d Deps) *Module {
	repo := NewRepo(d.Pool)
	var opts []ServiceOption
	if d.Currency != "" {
		opts = append(opts, WithCurrency(d.Currency))
	}
	if d.GeoIP != nil {
		opts = append(opts, WithGeoIP(d.GeoIP))
	}
	if d.AuthCodes != nil {
		opts = append(opts, WithAuthCodes(d.AuthCodes))
	}
	if d.OTPQueue != nil {
		opts = append(opts, WithOTPQueue(d.OTPQueue))
	}
	opts = append(opts, WithAllowedRedirectOrigins(d.AuthRedirectAllowedOrigins))
	svc := NewService(repo, d.Issuer, d.OTP, d.Providers, opts...)
	return &Module{
		Service:    svc,
		controller: newController(svc, d.RU, d.TrustedProxyCount),
		repo:       repo,
		ru:         d.RU,
		issuer:     d.Issuer,
		log:        d.Log,
	}
}

// SetOnboardingHook wires the post-signup trial starter after construction (the subscription module
// is built after identity at the composition root, so this is set then, not in New). A one-way seam:
// identity depends on a plain func, never on the subscription package.
func (m *Module) SetOnboardingHook(h func(ctx context.Context, businessID uuid.UUID) error) {
	if s, ok := m.Service.(*service); ok {
		s.onboarding = h
	}
}

// SetSeatLimits wires the plan's seat limits (Kitchen/Waiter app seats) after construction.
func (m *Module) SetSeatLimits(l SeatLimits) {
	if sv, ok := m.Service.(*service); ok && l != nil {
		sv.seats = l
	}
}

// SetBillingSeam wires the subscription seam for onboarding checkout (F7). Set at the composition root
// after the subscription module is built. nil leaves onboarding billing failing closed.
func (m *Module) SetBillingSeam(b BillingSeam) {
	if s, ok := m.Service.(*service); ok && b != nil {
		s.billing = b
	}
}

// SetSignInEvent wires the best-effort new-sign-in outbox emitter (drives the 06 security email). Set
// at the composition root to a standalone pool enqueue. nil is ignored.
func (m *Module) SetSignInEvent(fn func(ctx context.Context, businessID uuid.UUID, kind string, payload any)) {
	if s, ok := m.Service.(*service); ok && fn != nil {
		s.signInEvent = fn
	}
}

// Init runs one-time, non-destructive setup: assert every message key this module registers is
// present. Schema is owned by migrations, so there is nothing to create here.
func (m *Module) Init(ctx context.Context) error {
	return messages.MustHave(requiredMessageKeys()...)
}

// Register mounts the identity routes under the given group (RFC §2a route map). It owns its own
// middleware order: public auth endpoints are open (rate-limited by the caller's mw); everything
// else sits behind Authenticator, and owner-only screens behind RequireOwner.
func (m *Module) Register(r *gin.RouterGroup, publicMW ...gin.HandlerFunc) {
	ag := r.Group("/auth")
	{
		// public: signup, login, refresh. Rate-limited via publicMW.
		// /signup and /login are the auth INTENTS: called with just {email} they INITIATE (issue the
		// OTP challenge, returning a ChallengeView); called with a `code` they verify (login → tokens,
		// signup → create). See auth-method-negotiation-design.md.
		// /otp is the OLD client-driven primitive — kept working but DEPRECATED: clients should move to
		// initiating via /login or /signup. Retire it once no client calls it (confirm via logs).
		pub := ag.Group("")
		pub.Use(publicMW...)
		pub.POST("/otp", cosmos.Public(), m.controller.requestOTP) // deprecated — see note above
		pub.POST("/signup", cosmos.Public(), m.controller.signup)
		// sprint 021 F5: identity-only signup (slimmed) — {email,name,code} → identity token for the wizard.
		pub.POST("/signup/identity", cosmos.Public(), m.controller.signupIdentity)
		pub.POST("/login", cosmos.Public(), m.controller.login)
		pub.POST("/refresh", cosmos.Public(), m.controller.refresh)
		// cross-app login handoff (sprint 011): accounts. mints a one-time code (/authorize), the target
		// app burns it for tokens (/exchange). Both public + rate-limited like the rest of /auth/*.
		pub.POST("/authorize", cosmos.Public(), m.controller.authorize)
		pub.POST("/exchange", cosmos.Public(), m.controller.exchange)
		// sprint 021 (F3 direct-mode login): list the identity's accesses after one OTP verify.
		pub.POST("/accesses", cosmos.Public(), m.controller.accesses)
		// sprint 021 (F5/F6/F7 onboarding wizard): identity-token-authorized (not a session yet). Create a
		// business under the identity, read/advance the resumable progress, complete (mints owner handoff).
		pub.POST("/onboarding/businesses", cosmos.Public(), m.controller.onboardingCreateBusiness)
		pub.GET("/onboarding/progress", cosmos.Public(), m.controller.onboardingGet)
		pub.POST("/onboarding/advance", cosmos.Public(), m.controller.onboardingAdvance)
		pub.POST("/onboarding/complete", cosmos.Public(), m.controller.onboardingComplete)
		// F7 checkout (identity-token-scoped billing proxy, RFC §7.5): plans, hosted add-card, subscribe.
		pub.GET("/onboarding/plans", cosmos.Public(), m.controller.onboardingPlans)
		pub.POST("/onboarding/subscribe", cosmos.Public(), m.controller.onboardingSubscribe)

		// authenticated session actions
		sec := ag.Group("")
		sec.Use(m.Authenticator())
		sec.POST("/logout", cosmos.Require(catalogue.PermAuthLogout), m.controller.logout)
		sec.GET("/me", cosmos.Require(catalogue.PermAuthSessionViewMe), m.controller.me)
		sec.GET("/me/accesses", cosmos.Require(catalogue.PermAuthAccessesList), m.controller.myAccesses) // sprint 021 F8: in-app switcher
		sec.POST("/pin", cosmos.RequireAny(catalogue.PermAccountPinSetOwn, catalogue.PermTeamStaffResetPin), m.controller.setPIN)
		sec.POST("/pin/verify", cosmos.Require(catalogue.PermAccountPinVerifyOwn), m.controller.verifyPIN)
	}

	// Account security — the signed-in user managing their OWN account (#1 password, #2 2FA, #4
	// sessions). Authenticated self-service: every handler reads the user + sid from the token, so a
	// plain Authenticator() gate is the whole authz (no per-user permission — you can always manage
	// yourself). Mounted under /owner/account to match the owner Settings → Security screen, though
	// the actions are user-level (a staff member could use the same surface if the UI exposed it).
	acct := r.Group("/owner/account")
	acct.Use(m.Authenticator())
	{
		acct.POST("/password", cosmos.Require(catalogue.PermAccountPasswordChange), m.controller.changePassword)
		acct.GET("/2fa", cosmos.Require(catalogue.PermAccount2faView), m.controller.twoFactorStatus)
		acct.POST("/2fa/totp/enrol", cosmos.Require(catalogue.PermAccount2faEnrol), m.controller.enrolTotp)
		acct.POST("/2fa/totp/verify", cosmos.Require(catalogue.PermAccount2faEnrol), m.controller.verifyTotp)
		acct.POST("/2fa/totp/disable", cosmos.Require(catalogue.PermAccount2faDisable), m.controller.disableTotp)
		acct.POST("/2fa/backup-codes", cosmos.Require(catalogue.PermAccount2faBackupCodes), m.controller.regenerateBackupCodes)
		acct.GET("/sessions", cosmos.Require(catalogue.PermAccountSessionsList), m.controller.listSessions)
		acct.DELETE("/sessions/:sessionId", cosmos.Require(catalogue.PermAccountSessionsRevoke), m.controller.revokeSession)
		acct.POST("/sessions/revoke-others", cosmos.Require(catalogue.PermAccountSessionsRevokeOthers), m.controller.revokeOtherSessions)
	}

	// owner-only: roles + the permission catalogue (RFC §5e).
	owner := r.Group("/owner")
	owner.Use(m.Authenticator()) // sprint 022: access is per-route (cosmos.Require), not "is the owner"
	{
		owner.GET("/permissions", cosmos.Require(catalogue.PermTeamPermissionsView), m.controller.permissionsCatalogue)
		owner.GET("/roles", cosmos.Require(catalogue.PermTeamRolesList), m.controller.listRoles)
		owner.POST("/roles", cosmos.Require(catalogue.PermTeamRolesCreate), m.controller.createRole)
		owner.PATCH("/roles/:roleId", cosmos.Require(catalogue.PermTeamRolesUpdate), m.controller.updateRole)
		owner.POST("/roles/:roleId/reset", cosmos.Require(catalogue.PermTeamRolesUpdate), m.controller.resetRole)
		// staff management (FLAG-01): owner adds/lists staff tied to a role. Login is OTP-by-email,
		// so creating the user is the whole invite — no separate password-set/acceptance flow.
		owner.GET("/staff", cosmos.Require(catalogue.PermTeamStaffList), m.controller.listStaff)
		owner.POST("/staff", cosmos.Require(catalogue.PermTeamStaffInvite), m.controller.createStaff)
		// GAP 12: reassign a staff member's home branch/role (or fix name/phone). The invite can't
		// set a home branch, so CreateStaff defaults it to the business's branch; this is how an owner
		// moves a teammate or corrects a wrong assignment once multi-branch exists.
		owner.PATCH("/staff/:staffId", cosmos.RequireAny(catalogue.PermTeamStaffAssignRole, catalogue.PermTeamStaffSetAccess, catalogue.PermTeamStaffSetBranches), m.controller.updateStaff)
		// #7: disable/enable is PATCH {active:bool}; remove is a hard delete. Both reuse the owner
		// guard in the service (the owner is never a disableable/removable staff row).
		owner.DELETE("/staff/:staffId", cosmos.Require(catalogue.PermTeamStaffRemove), m.controller.removeStaff)
	}
}

// compile-time: the OTP store and provider registry concrete types satisfy the module's seams.
var (
	_ otpStore         = (*auth.OTPStore)(nil)
	_ providerResolver = (*providers.Registry)(nil)
	_ authCodeStore    = (*auth.AuthCodeStore)(nil)
)

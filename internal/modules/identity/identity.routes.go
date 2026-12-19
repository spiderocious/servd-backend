package identity

import (
	"context"
	"log/slog"

	"servd/backend/internal/platform/auth"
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
	OTP       otpStore            // *auth.OTPStore
	Providers providerResolver    // *providers.Registry
	Currency  string              // platform default currency for new businesses
	Log       *slog.Logger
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
	svc := NewService(repo, d.Issuer, d.OTP, d.Providers, opts...)
	return &Module{
		Service:    svc,
		controller: newController(svc, d.RU),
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
		pub.POST("/otp", m.controller.requestOTP) // deprecated — see note above
		pub.POST("/signup", m.controller.signup)
		pub.POST("/login", m.controller.login)
		pub.POST("/refresh", m.controller.refresh)

		// authenticated session actions
		sec := ag.Group("")
		sec.Use(m.Authenticator())
		sec.POST("/logout", m.controller.logout)
		sec.GET("/me", m.controller.me)
		sec.POST("/pin", m.controller.setPIN)
		sec.POST("/pin/verify", m.controller.verifyPIN)
	}

	// owner-only: roles + the permission catalogue (RFC §5e).
	owner := r.Group("/owner")
	owner.Use(m.Authenticator(), m.RequireOwner())
	{
		owner.GET("/permissions", m.controller.permissionsCatalogue)
		owner.GET("/roles", m.controller.listRoles)
		owner.POST("/roles", m.controller.createRole)
		owner.PATCH("/roles/:roleId", m.controller.updateRole)
		// staff management (FLAG-01): owner adds/lists staff tied to a role. Login is OTP-by-email,
		// so creating the user is the whole invite — no separate password-set/acceptance flow.
		owner.GET("/staff", m.controller.listStaff)
		owner.POST("/staff", m.controller.createStaff)
		// GAP 12: reassign a staff member's home branch/role (or fix name/phone). The invite can't
		// set a home branch, so CreateStaff defaults it to the business's branch; this is how an owner
		// moves a teammate or corrects a wrong assignment once multi-branch exists.
		owner.PATCH("/staff/:staffId", m.controller.updateStaff)
		// #7: disable/enable is PATCH {active:bool}; remove is a hard delete. Both reuse the owner
		// guard in the service (the owner is never a disableable/removable staff row).
		owner.DELETE("/staff/:staffId", m.controller.removeStaff)
	}
}

// compile-time: the OTP store and provider registry concrete types satisfy the module's seams.
var (
	_ otpStore         = (*auth.OTPStore)(nil)
	_ providerResolver = (*providers.Registry)(nil)
)

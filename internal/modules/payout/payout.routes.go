package payout

import (
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"context"
	"log/slog"
	"time"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"servd/backend/internal/platform/pinref"
)

// Deps are injected by the composition root. Payouts are OWNER-ONLY (RFC §6h — the owner requests
// and a manager approves; in this model the owner holds manager authority). The bank list is public
// reference data the payout-setup UI reads.
type Deps struct {
	Pool     *pgxpool.Pool
	RU       *httpx.ResponseUtil
	Log      *slog.Logger
	Provider Provider
	Balances Balances
	Banks    Banks
	// Add-account OTP flow (step 2 confirmation). All three nil/unset ⇒ adding an account is disabled.
	OTP      OTPStore
	OTPQueue OTPQueue
	Redis    *goredis.Client // pending-account store (10-min TTL)
	// AccountCooldown is how long a new account waits before it can receive a payout (C-08; 24h in prod).
	AccountCooldown time.Duration
	Principal       PrincipalFunc
	// SessionID returns the caller's session id (binds a PIN reference to the session). Optional.
	SessionID func(c *gin.Context) string
	// PinStore issues/consumes PIN references + lockout (C-08 T0). Required for the PIN routes.
	PinStore *pinref.Store
	Auth     gin.HandlerFunc
	// RequireRequestPayouts gates the staff request route (permission request-payouts); nil ⇒ route not mounted.
	RequireRequestPayouts gin.HandlerFunc
	RequireOwner          gin.HandlerFunc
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
	pinGuard      pinref.GuardDeps
	requestPerm   gin.HandlerFunc
}

func New(d Deps) *Module {
	banks := d.Banks
	if banks == nil {
		banks = StaticBanks{}
	}
	svc := NewService(NewRepo(d.Pool), d.Provider, d.Balances, banks, d.Log)
	svc.WithAccountCooldown(d.AccountCooldown)
	svc.WithPinStore(d.PinStore)
	if d.OTP != nil && d.OTPQueue != nil && d.Redis != nil {
		svc.WithAddFlow(AddFlow{OTP: d.OTP, Queue: d.OTPQueue, Pending: RedisPending{Redis: d.Redis}})
	}
	return &Module{
		controller:    newController(svc, d.RU, d.Principal, d.SessionID),
		Service:       svc,
		svc:           svc,
		auth:          d.Auth,
		requireOwner:  d.RequireOwner,
		requireActive: d.RequireActive,
		requestPerm:   d.RequireRequestPayouts,
		pinGuard: pinref.GuardDeps{
			Store:  d.PinStore,
			HasPin: svc.HasPin,
			Principal: func(c *gin.Context) (string, string, string, bool) {
				biz, _, user, ok := d.Principal(c)
				sid := ""
				if d.SessionID != nil {
					sid = d.SessionID(c)
				}
				return biz, user, sid, ok
			},
			RU: d.RU,
		},
	}
}

// PinGuard returns the route guard demanding a valid PIN reference for `purpose` (a no-op when the business has no
// PIN). Exported so other modules (wallet auto-payout settings) protect their routes with the same infrastructure.
func (m *Module) PinGuard(purpose string) gin.HandlerFunc { return m.pinGuard.Require(purpose) }

// SetAccountChangedEvent wires the best-effort payout-account-changed outbox emitter (16 email). Set
// at the composition root to a standalone pool enqueue. nil is ignored.
func (m *Module) SetAccountChangedEvent(fn func(ctx context.Context, businessID uuid.UUID, payload any)) {
	m.svc.SetAccountChangedEvent(fn)
}

func (m *Module) Init(ctx context.Context) error {
	return messages.MustHave(append(requiredMessageKeys(), pinref.RequiredMessageKeys()...)...)
}

// Register mounts the payout routes (RFC §10 owner payouts + §6h bank reference).
func (m *Module) Register(r *gin.RouterGroup) {
	// public bank list for the payout-account form.
	r.GET("/ref/banks", cosmos.Public(), m.controller.banks)

	// staff payout REQUEST (a manager asks; the owner approves with their PIN). Mounted only when the
	// permission gate is wired.
	if m.requestPerm != nil {
		staff := r.Group("/staff")
		staff.Use(m.auth, m.requestPerm)
		if m.requireActive != nil {
			staff.Use(m.requireActive)
		}
		staff.POST("/payout-requests", cosmos.Require(catalogue.PermFinancePayoutsRequestStaff), m.controller.requestAsManager)
	}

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
		owner.GET("/payouts", cosmos.Require(catalogue.PermFinancePayoutsList), m.controller.listPayouts)
		owner.POST("/payouts", cosmos.Require(catalogue.PermFinancePayoutsRequest), m.PinGuard(pinref.PurposeRequest), m.controller.request)
		owner.GET("/payouts/:id", cosmos.Require(catalogue.PermFinancePayoutsList), m.controller.getPayout)
		owner.POST("/payouts/:id/approve", cosmos.Require(catalogue.PermFinancePayoutsApprove), m.PinGuard(pinref.PurposeApprove), m.controller.approve)
		owner.POST("/payouts/:id/reject", cosmos.Require(catalogue.PermFinancePayoutsReject), m.controller.reject)

		// available balance (RFC §6d.iv)
		owner.GET("/payout-balance", cosmos.Require(catalogue.PermFinanceBalanceView), m.controller.balance)

		// payout PIN (C-08): status + set/change (the PIN itself is never returned)
		owner.GET("/payout-pin", cosmos.Require(catalogue.PermFinancePayoutPinStatus), m.controller.pinStatus)
		owner.PUT("/payout-pin", cosmos.Require(catalogue.PermFinancePayoutPinSet), m.PinGuard(pinref.PurposePinChange), m.controller.setPin)
		owner.POST("/payout-pin/verify", cosmos.Require(catalogue.PermFinancePayoutPinVerify), m.controller.verifyPin)

		// payout accounts
		owner.GET("/payout-accounts", cosmos.Require(catalogue.PermFinanceAccountsList), m.controller.listAccounts)
		// adding an account is two steps: POST (re-validate + email a code) then /confirm (verify → save).
		owner.POST("/payout-accounts", cosmos.Require(catalogue.PermFinanceAccountsAdd), m.controller.addAccount)
		owner.POST("/payout-accounts/confirm", cosmos.Require(catalogue.PermFinanceAccountsAdd), m.controller.confirmAccount)
		owner.POST("/payout-accounts/resend", cosmos.Require(catalogue.PermFinanceAccountsAdd), m.controller.resendAccountOTP)
		owner.PATCH("/payout-accounts/:id/default", cosmos.Require(catalogue.PermFinanceAccountsSetDefault), m.PinGuard(pinref.PurposeDefaultAccount), m.controller.setDefaultAccount)
		// name-enquiry lives under its own prefix so 'resolve' doesn't collide with the :id wildcard.
		owner.POST("/resolve-account", cosmos.Require(catalogue.PermFinanceAccountsAdd), m.controller.resolve)
	}
}

// HasPin reports whether the business has set a payout PIN (wallet auto-payout settings use it).
func (m *Module) HasPin(ctx context.Context, businessID string) (bool, error) {
	return m.svc.HasPin(ctx, businessID)
}

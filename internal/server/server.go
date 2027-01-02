// Package server is the composition root for the api process role (RFC §9e): it builds the
// Gin engine, applies the deliberate middleware chain, mounts the platform routes (/healthz),
// the versioned API group (/api/v1), and each module's routes. This is the ONLY place concrete
// types meet; everything else depends on interfaces.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/admin"
	"servd/backend/internal/modules/aisnap"
	"servd/backend/internal/modules/business"
	"servd/backend/internal/modules/call"
	configmod "servd/backend/internal/modules/config"
	"servd/backend/internal/modules/customer"
	"servd/backend/internal/modules/identity"
	"servd/backend/internal/modules/lead"
	"servd/backend/internal/modules/menu"
	"servd/backend/internal/modules/order"
	partnermod "servd/backend/internal/modules/partner"
	"servd/backend/internal/modules/payment"
	"servd/backend/internal/modules/payout"
	"servd/backend/internal/modules/report"
	"servd/backend/internal/modules/shift"
	"servd/backend/internal/modules/snapphone"
	"servd/backend/internal/modules/subscription"
	"servd/backend/internal/modules/support"
	tablemod "servd/backend/internal/modules/table"
	"servd/backend/internal/modules/tax"
	"servd/backend/internal/modules/upload"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/ai"
	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/businesscopy"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/config"
	"servd/backend/internal/platform/configstore"
	"servd/backend/internal/platform/exportjob"
	"servd/backend/internal/platform/geoip"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/lifecycleemails"
	"servd/backend/internal/platform/metrics"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/mongo"
	"servd/backend/internal/platform/notify"
	"servd/backend/internal/platform/otpdelivery"
	"servd/backend/internal/platform/outbox"
	"servd/backend/internal/platform/payoutalerts"
	"servd/backend/internal/platform/pinref"
	"servd/backend/internal/platform/postgres"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/queue"
	"servd/backend/internal/platform/redis"
	"servd/backend/internal/platform/sse"
	"servd/backend/internal/platform/transactional"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
)

// Server bundles the configured engine and the resources it owns.
type Server struct {
	Engine    *gin.Engine
	cfg       config.Config
	pg        *postgres.Client
	mongo     *mongo.Client
	redis     *redis.Client
	log       *slog.Logger
	orderSvc  order.Service        // exposed so the worker can drive 30s auto-advance (RFC §3d.iv)
	subSvc    subscription.Service // worker renewal scheduler (RFC §6e)
	payoutSvc payout.Service       // worker payout executor + verify-before-retry (RFC §6h)
}

// OrderService exposes the order module's worker seam (auto-advance) to cmd/worker.
func (s *Server) OrderService() order.Service { return s.orderSvc }

// SubscriptionService exposes the renewal scheduler seam to cmd/worker.
func (s *Server) SubscriptionService() subscription.Service { return s.subSvc }

// PayoutService exposes the payout executor seam to cmd/worker.
func (s *Server) PayoutService() payout.Service { return s.payoutSvc }

// queueKeyAiSnap is the Redis list the AI-Snap extraction work queue uses (RFC-002 §3e). Shared by
// the api process (CreateJob pushes) and cmd/worker (the consumer pops), so it lives here in the
// composition root where both reach it.
const queueKeyAiSnap = "queue:aisnap"

// AiSnapQueueKey exposes the queue key to cmd/worker so the consumer binds the same list.
func AiSnapQueueKey() string { return queueKeyAiSnap }

// queueKeyExport is the Redis list the generic async export engine uses (internal/platform/exportjob,
// note-01 #11). Producer-agnostic — reports today, other producers later all share this one queue. The
// api process (RequestExport pushes) and cmd/worker (the consumer pops) bind the same list.
const queueKeyExport = "queue:export"

// ExportQueueKey exposes the export queue key to cmd/worker so the consumer binds the same list.
func ExportQueueKey() string { return queueKeyExport }

// New builds the server: connects nothing itself except wiring (Postgres + Mongo + Redis are
// passed in, already connected), registers middleware + routes, and runs each module's one-time
// Init.
func New(ctx context.Context, cfg config.Config, pg *postgres.Client, mc *mongo.Client, rc *redis.Client, log *slog.Logger) (*Server, error) {
	if cfg.IsProd() {
		gin.SetMode(gin.ReleaseMode)
	}
	ru := httpx.NewResponseUtil(cfg.Locale).WithLogger(log)

	engine := gin.New()
	// Deliberate chain (RFC §2a):
	engine.Use(httpx.RequestID())
	engine.Use(httpx.AccessLog(log))
	engine.Use(metrics.Middleware()) // request count + latency by route template
	engine.Use(httpx.Recovery(ru, log))
	engine.Use(httpx.CORS(cfg.AllowOrigins))
	var auditSink audit.Writer
	engine.Use(auditWrites(func() audit.Writer { return auditSink }, log)) // one audit entry per successful owner/staff write (QA 2027-01-01)
	engine.Use(httpx.Harden(ru))                                           // body cap, NUL refusal, nosniff / no-store (QA, sprint 022)

	s := &Server{Engine: engine, cfg: cfg, pg: pg, mongo: mc, redis: rc, log: log}

	// --- platform routes ---
	engine.GET("/healthz", cosmos.Public(), s.healthz)
	engine.GET("/metrics", cosmos.Public(), metrics.Handler()) // Prometheus scrape (RFC §4c); ledger-imbalance gauge lives here
	engine.NoRoute(func(c *gin.Context) { ru.FailCode(c, codes.NotFound) })

	// --- rate limiter for the public endpoint (per-IP fixed window, fail-open) ---
	demoLimiter := httpx.NewRateLimiter(rc.Raw(), httpx.RateLimitConfig{
		Max:               cfg.RateLimitMax,
		Window:            cfg.RateLimitWindow,
		Prefix:            "rl:demo",
		TrustedProxyCount: cfg.TrustedProxyCount,
	}, ru, log)

	// --- mail notifier (pluggable provider; noop when no key, so bookings never depend on it) ---
	notifier := buildNotifier(cfg, log)

	// --- platform services the domain modules share: config store, provider registry (global
	// selection), OTP store, token issuer. Built once, here in the composition root. ---
	cfgStore := configstore.New(pg.Pool(), rc.Raw(), 60*time.Second)
	registry := buildProviders(cfgStore, cfg, log)
	var otpOpts []auth.Option
	if cfg.DevOTP {
		log.Warn("DEV OTP ENABLED — every OTP challenge issues a fixed code; auth is effectively open",
			"code", cfg.DefaultOTP, "env", cfg.Env)
		otpOpts = append(otpOpts, auth.WithFixedCode(cfg.DefaultOTP))
	}
	otpStore := auth.NewOTPStore(rc.Raw(), otpOpts...)
	// Cross-app login-handoff code store (sprint 011): short opaque codes in Redis, 60s TTL, single-use.
	authCodeStore := auth.NewAuthCodeStore(rc.Raw())
	issuer := auth.NewIssuer(cfg.JWTSecret, cfg.AccessTTL, cfg.RefreshTTL)

	// --- auth rate limiter: the OTP/login/signup endpoints are public and abusable, so they get
	// their own per-IP window (reusing the public-endpoint limiter policy). ---
	authLimiter := httpx.NewRateLimiter(rc.Raw(), httpx.RateLimitConfig{
		Max:               cfg.AuthRateLimitMax, // FLAG-10: own budget, loosened in non-prod
		Window:            cfg.AuthRateLimitWindow,
		Prefix:            "rl:auth",
		TrustedProxyCount: cfg.TrustedProxyCount,
	}, ru, log)

	// --- modules under /api/v1 ---
	v1 := engine.Group("/api/v1")

	leadMod := lead.New(lead.Deps{DB: mc.DB(), RU: ru, Notifier: notifier, Log: log})
	if err := leadMod.Init(ctx); err != nil {
		return nil, err
	}
	leadMod.Register(v1, demoLimiter.Middleware())

	// Async OTP delivery: the request path issues the code into Redis + enqueues an outbox event; the
	// worker (cmd/worker) sends it with retry/backoff, so a mail-provider outage can't stall login.
	otpQueue := otpdelivery.NewQueue(pg.Pool())
	identityMod := identity.New(identity.Deps{
		OTPQueue:          otpQueue,
		Pool:              pg.Pool(),
		RU:                ru,
		Issuer:            issuer,
		OTP:               otpStore,
		Providers:         registry,
		Currency:          cfg.Currency,
		Log:               log,
		TrustedProxyCount: cfg.TrustedProxyCount,
		// Cross-app login handoff (sprint 011): the code store + the redirect allow-list. An empty
		// allow-list fails closed (every /auth/authorize is rejected).
		AuthCodes:                  authCodeStore,
		AuthRedirectAllowedOrigins: cfg.AuthRedirectAllowedOrigins,
		// GeoIP is a first-class, admin-switchable provider (config_entries provider.geoip): noop
		// (default), mock (scripted), or ipapi (hosted ip-api.com — opt-in, sends the IP to a third
		// party). The registry reads the live choice per login; geo never blocks or fails a sign-in.
		GeoIP: geoip.FromRegistry(func(ctx context.Context) geoip.Resolver { return registry.GeoIP(ctx) }),
	})
	if err := identityMod.Init(ctx); err != nil {
		return nil, err
	}
	// New-sign-in security email (06): emit a best-effort outbox event on owner login, outside the
	// login tx (the session is already committed; the email is enrichment). The worker's billing-emails
	// dispatcher turns it into the designed email, deduped per device.
	identityMod.SetSignInEvent(func(ectx context.Context, businessID uuid.UUID, kind string, payload any) {
		if err := outbox.Enqueue(ectx, pg.Pool(), kind, &businessID, nil, payload); err != nil {
			log.Warn("new sign-in event enqueue failed", "err", err.Error())
		}
	})
	identityMod.Register(v1, authLimiter.Middleware())

	// Business module: owner-facing profile / branches / areas / devices / settings. It reuses the
	// identity module's auth middleware and permission gate, and a principal accessor — so it never
	// imports the identity package (one-directional dependency, RFC §9c).
	// Audit log (Mongo, 12-month TTL) — a platform read+write seam shared by the owner read model
	// (business module, owner-scoped) and the admin console. Built here so both can hold it.
	auditLog := audit.New(mc.Collection(audit.Collection()))
	if err := auditLog.EnsureIndexes(ctx); err != nil {
		return nil, err
	}
	auditSink = auditLog // late-bound: the middleware below is mounted first (route groups copy middleware when created)

	// The generic async export engine (internal/platform/exportjob, note-01 #11): "render a file off
	// the request path, store it, hand back a link, email it". ONE table, queue, status machine and
	// worker shared by every producer — the business audit log and the owner reports register on it
	// below; new producers add one Register call. The api enqueues (RequestExport pushes onto
	// queueKeyExport); cmd/worker pops and drives each job. Storage + mailer are the global registry
	// selection (mock in dev, R2/SMTP in prod).
	exportEngine := exportjob.New(exportjob.Deps{
		Repo:    exportjob.NewRepo(pg.Pool()),
		Queue:   queue.New(rc.Raw(), queueKeyExport),
		Storage: registry,
		Mailer:  registry,
		BaseURL: cfg.Mail.SiteURL,
		Log:     log,
	})

	businessMod := business.New(business.Deps{
		Pool:               pg.Pool(),
		RU:                 ru,
		Auth:               identityMod.Authenticator(),
		RequireManage:      superseded,
		RequireOwner:       superseded,
		RequireViewReports: superseded,
		Audit:              auditLog,
		Export:             exportEngine, // business is the "audit" producer
		Principal: func(c *gin.Context) (string, string, bool) {
			p, ok := identity.CurrentPrincipal(c)
			if !ok {
				return "", "", false
			}
			return p.BusinessID.String(), p.UserID.String(), true
		},
	})
	if err := businessMod.Init(ctx); err != nil {
		return nil, err
	}
	exportEngine.Register(business.ProducerKey, businessMod.Renderer())
	businessMod.Register(v1)

	// Shared principal accessors (bridge identity → other modules without an import cycle).
	taxPrincipal := func(c *gin.Context) (string, string, bool) {
		p, ok := identity.CurrentPrincipal(c)
		if !ok {
			return "", "", false
		}
		return p.BusinessID.String(), p.BranchScope, true
	}
	menuPrincipal := func(c *gin.Context) (string, string, string, bool) {
		p, ok := identity.CurrentPrincipal(c)
		if !ok {
			return "", "", "", false
		}
		return p.BusinessID.String(), p.BranchScope, p.UserID.String(), true
	}

	// Config / reference data (call reasons, rates, public boot, geo/types).
	cfgPrincipal := func(c *gin.Context) (string, bool) {
		p, ok := identity.CurrentPrincipal(c)
		if !ok {
			return "", false
		}
		return p.BusinessID.String(), true
	}
	configMod := configmod.New(configmod.Deps{
		Pool:         pg.Pool(),
		Redis:        rc.Raw(),
		RU:           ru,
		BaseCurrency: cfg.Currency,
		Principal:    cfgPrincipal,
		Auth:         identityMod.Authenticator(),
		OptionalAuth: identityMod.OptionalAuthenticator(),
		RequireOwner: superseded,
	})
	if err := configMod.Init(ctx); err != nil {
		return nil, err
	}
	configMod.Register(v1)

	// Tax rules + compute. Its Service is the pricing seam the order module will use (Phase 2).
	taxMod := tax.New(tax.Deps{
		Pool:         pg.Pool(),
		RU:           ru,
		Currency:     cfg.Currency,
		Principal:    taxPrincipal,
		Auth:         identityMod.Authenticator(),
		RequireOwner: superseded,
	})
	if err := taxMod.Init(ctx); err != nil {
		return nil, err
	}
	taxMod.Register(v1)

	// Menu: guest read composition + owner authoring + kitchen 86-board. Adapts identity's
	// table-token resolver and business's profile into its narrow seams (one-way dependency).
	menuGuestLimiter := httpx.NewRateLimiter(rc.Raw(), httpx.RateLimitConfig{
		Max:               120, // generous: a guest refreshes the menu often while browsing
		Window:            time.Minute,
		Prefix:            "rl:guestmenu",
		TrustedProxyCount: cfg.TrustedProxyCount,
	}, ru, log)
	// A table's custom link (slug) resolves like a QR token for every guest-facing module (note-2 #42).
	guestIdentity := newSlugAwareIdentity(identityMod.Service, pg.Pool())
	menuMod := menu.New(menu.Deps{
		Pool:           pg.Pool(),
		RU:             ru,
		Currency:       cfg.Currency,
		Tokens:         tokenResolver{svc: guestIdentity, pool: pg.Pool()},
		Business:       businessInfo{svc: businessMod.Service},
		Principal:      menuPrincipal,
		Auth:           identityMod.Authenticator(),
		RequireEdit:    superseded,
		RequireSoldOut: superseded,
		GuestLimiter:   menuGuestLimiter.Middleware(),
		PreviewSecret:  cfg.JWTSecret,
		Audit:          auditLog,
	})
	if err := menuMod.Init(ctx); err != nil {
		return nil, err
	}
	menuMod.Register(v1)

	// Order: guest ordering + kitchen tickets + table sessions + SSE live (RFC §3d, §3e). Prices
	// every line server-side through the menu module's PriceLine seam, freezes tax via the tax
	// module's ComputeForOrder seam, and resolves the guest's table token via identity — all behind
	// narrow adapters defined at this composition root so the order module imports none of them.
	orderGuestLimiter := httpx.NewRateLimiter(rc.Raw(), httpx.RateLimitConfig{
		Max:               40, // a guest places far fewer orders than it refreshes a menu
		Window:            time.Minute,
		Prefix:            "rl:guestorder",
		TrustedProxyCount: cfg.TrustedProxyCount,
	}, ru, log)
	orderMod := order.New(order.Deps{
		Pool:                pg.Pool(),
		RU:                  ru,
		Currency:            cfg.Currency,
		Log:                 log,
		Pricer:              orderPricer{svc: menuMod.Service},
		Taxer:               orderTaxer{svc: taxMod.Service},
		Tokens:              orderTokens{svc: guestIdentity, pool: pg.Pool()},
		Principal:           menuPrincipal,
		Auth:                identityMod.Authenticator(),
		RequireTakeOrders:   superseded,
		RequireMarkServed:   superseded,
		RequireCancel:       superseded,
		RequireManageTables: superseded,
		RequireViewReports:  superseded,
		GuestLimiter:        orderGuestLimiter.Middleware(),
	})
	if err := orderMod.Init(ctx); err != nil {
		return nil, err
	}
	// #30 — wire the owner's typed preferences into placement (auto-accept + target prep). businessMod
	// is already built above, so this is a straight post-construction wire.
	orderMod.WirePrefs(orderPrefs{svc: businessMod.Service})
	// AD2-F1 — gate order-taking on tenancy status: a suspended business can't take new orders, on the
	// guest path too (which the money-route suspension middleware can't reach, having no principal).
	// Reads status straight from Postgres, like newSuspensionGate; fail-open on error (service side).
	orderMod.WireStatus(orderStatus{q: db.New(pg.Pool())})
	orderMod.Register(v1)
	s.orderSvc = orderMod.Service

	// Call: guest "call a waiter" + waiter board + kitchen "order is late" (RFC §3e.i, §8d.ii). The
	// token resolver yields the table's area too (via a one-row lookup on the pool) so call.created
	// can route to the waiters covering that area.
	callGuestLimiter := httpx.NewRateLimiter(rc.Raw(), httpx.RateLimitConfig{
		Max:               20, // the 2-min throttle is the real guard; this stops token-scan abuse
		Window:            time.Minute,
		Prefix:            "rl:guestcall",
		TrustedProxyCount: cfg.TrustedProxyCount,
	}, ru, log)
	callMod := call.New(call.Deps{
		Pool:              pg.Pool(),
		RU:                ru,
		Log:               log,
		Tokens:            callTokens{svc: guestIdentity, pool: pg.Pool()},
		Principal:         menuPrincipal,
		Auth:              identityMod.Authenticator(),
		RequireTableCalls: superseded,
		GuestLimiter:      callGuestLimiter.Middleware(),
	})
	if err := callMod.Init(ctx); err != nil {
		return nil, err
	}
	callMod.Register(v1)

	// Shift: waiter Me (on/break/resume/end) + owner schedule-ahead CRUD (RFC §3e.ii).
	shiftMod := shift.New(shift.Deps{
		Pool:               pg.Pool(),
		RU:                 ru,
		Log:                log,
		Principal:          menuPrincipal,
		Auth:               identityMod.Authenticator(),
		RequireManageStaff: superseded,
	})
	if err := shiftMod.Init(ctx); err != nil {
		return nil, err
	}
	shiftMod.Register(v1)

	// Suspension gate for the money-moving + payout routes (BUG-08). A suspended tenant's refresh
	// sessions are revoked on suspend, but an access token minted just before suspension still
	// validates for ≤15m; this gate blocks the money routes in that window. Status is read from
	// Postgres and cached in Redis for a few seconds (these routes are low-RPS and human-triggered,
	// so this is NOT the general hot path the stateless-JWT decision protects). Fail-CLOSED on an
	// unreadable status for the money paths: better to block a withdrawal than let a suspended tenant
	// through on a transient blip.
	requireActiveBusiness := newSuspensionGate(pg.Pool(), rc.Raw(), ru, log)

	// Payment + ledger: pay-before/pay-at-table/cash + refunds + provider webhooks (RFC §6). Every
	// money move posts a balanced ledger journal in the same tx as the payment + order state flip.
	// The provider is the global registry selection; order facts come through a narrow lookup seam;
	// raw webhooks are captured to Mongo before processing.
	paymentMod := payment.New(payment.Deps{
		Pool:           pg.Pool(),
		Redis:          rc.Raw(),
		RU:             ru,
		Log:            log,
		Provider:       registry,
		Orders:         paymentOrders{svc: orderMod.Service},
		GuestOrders:    paymentGuestOrders{svc: orderMod.Service},
		Raw:            mongoRawCapture{mc: mc, log: log},
		Scheduler:      payment.NewRedisPollScheduler(rc.Raw()), // poll-first backoff for on-demand verify
		Principal:      menuPrincipal,
		Auth:           identityMod.Authenticator(),
		RequireCollect: superseded,
		RequireRefund:  superseded,
		GuestLimiter:   orderGuestLimiter.Middleware(),
		RequireActive:  requireActiveBusiness,
		RefundApproval: s.refundApprovalPolicy(pg.Pool()),
	})
	if err := paymentMod.Init(ctx); err != nil {
		return nil, err
	}
	paymentMod.Register(v1)

	// Subscription + billing: the SaaS plan catalogue, owner billing (change/cancel/pause/resume),
	// invoices, and the feature gate. The renewal scheduler (RFC §6e) is Servd-owned and runs on the
	// worker, charging the stored card-auth through the global payment provider.
	subscriptionMod := subscription.New(subscription.Deps{
		Pool:         pg.Pool(),
		RU:           ru,
		Log:          log,
		Provider:     registry,
		Principal:    menuPrincipal,
		Auth:         identityMod.Authenticator(),
		RequireOwner: superseded,
		Storage:      registry, // invoice-PDF download: render→store→presign via the active object store
	})
	if err := subscriptionMod.Init(ctx); err != nil {
		return nil, err
	}
	subscriptionMod.Register(v1)
	s.subSvc = subscriptionMod.Service
	installCosmos(pg.Pool(), rc.Raw(), ru, subscriptionMod.Service, log)
	// Start the 14-day trial when a new business signs up (one-way seam; identity holds only a func).
	identityMod.SetOnboardingHook(subscriptionMod.Service.EnsureTrialing)
	// Onboarding checkout seam (sprint 021 F7): the wizard's plan step lists plans, starts a hosted
	// add-card session, and starts the subscription — all through the subscription service, under the
	// identity token. One-way seam: identity holds only this adapter interface, never subscription.
	identityMod.SetBillingSeam(onboardingBilling{sub: subscriptionMod.Service})
	identityMod.SetSeatLimits(subscriptionMod.Service) // plan seats: Kitchen/Waiter app holders (D22-10/16)
	// Route card-setup-completion webhooks (Bachs payment_method.saved) from the payment webhook
	// endpoint to the subscription module, which owns card-on-file lifecycle (sprint 016).
	paymentMod.SetCardSetupHook(subscriptionMod.Service.HandleCardSetupWebhook)

	// Payout: restaurant withdrawals (RFC §6h). Name-enquiry + manager approval + provider Transfer,
	// with the available→payout ledger move in the same tx as the status flip and a verify-before-
	// retry worker pass. The available balance is read from the ledger (a pure view).
	payoutMod := payout.New(payout.Deps{
		Pool:     pg.Pool(),
		RU:       ru,
		Log:      log,
		Provider: registry,
		Balances: wallet.NewReader(pg.Pool()),
		// The active provider's own bank list (cached in Redis, static NIP list as last-resort fallback).
		Banks:         payout.ProviderBanks{Provider: registry, Redis: rc.Raw(), Log: log},
		OTP:           otpStore,
		OTPQueue:      otpQueue,
		Redis:         rc.Raw(),
		Principal:     menuPrincipal,
		Auth:          identityMod.Authenticator(),
		RequireOwner:  superseded,
		RequireActive: requireActiveBusiness,
		// T2: managers (permission request-payouts) can ASK for a payout; owners approve.
		RequireRequestPayouts: superseded,
		// C-08: a newly added payout account can receive payouts after this cooldown (default 24h; "0" disables).
		AccountCooldown: payoutAccountCooldown(),
		// C-08 T0: PIN references (verify route + route guards) — Redis-backed, lockout 5 wrong / 15 min.
		PinStore: pinref.New(rc.Raw()),
		SessionID: func(c *gin.Context) string {
			if p, ok := identity.CurrentPrincipal(c); ok {
				return p.SessionID
			}
			return ""
		},
	})
	// 16 payout-account-changed security email: best-effort outbox event when the default account changes.
	payoutMod.SetAccountChangedEvent(func(ectx context.Context, businessID uuid.UUID, payload any) {
		if err := outbox.Enqueue(ectx, pg.Pool(), "payout.account_changed", &businessID, nil, payload); err != nil {
			log.Warn("payout account-changed event enqueue failed", "err", err.Error())
		}
	})
	if err := payoutMod.Init(ctx); err != nil {
		return nil, err
	}
	payoutMod.Register(v1)
	s.payoutSvc = payoutMod.Service

	// Tables & QR (RFC §10h): owner table CRUD + pause/resume + menu-group assignment + QR issuance +
	// scan analytics, plus a PUBLIC scan hit when a guest opens a table QR. The QR short-link points
	// at the guest base host configured for this env.
	scanLimiter := httpx.NewRateLimiter(rc.Raw(), httpx.RateLimitConfig{
		Max:               60, // a guest opening a QR; generous, just stops token-scan abuse
		Window:            time.Minute,
		Prefix:            "rl:scan",
		TrustedProxyCount: cfg.TrustedProxyCount,
	}, ru, log)
	tableMod := tablemod.New(tablemod.Deps{
		Pool:                pg.Pool(),
		RU:                  ru,
		Log:                 log,
		GuestBaseURL:        cfg.GuestBaseURL,
		Principal:           menuPrincipal,
		Auth:                identityMod.Authenticator(),
		RequireManageTables: superseded,
		RequireTakeOrders:   superseded,
		ScanLimiter:         scanLimiter.Middleware(),
		Occupancy:           tableOccupancy{svc: orderMod.Service},
		Audit:               auditLog,
	})
	if err := tableMod.Init(ctx); err != nil {
		return nil, err
	}
	tableMod.Register(v1)

	// Post-construction wire (order is built before table): give the order module the table resolver
	// its staff order-placement path needs to tenant-guard the chosen table.
	orderMod.WireTables(orderTables{svc: tableMod.Service})

	// Customers section (sprint 019 F3): owner view of phone-grouped guests who shared their details.
	// Gated by manage-tables — the same permission that turns "Ask for guest details" on per table.
	customerMod := customer.New(customer.Deps{
		Pool:                pg.Pool(),
		RU:                  ru,
		Log:                 log,
		Principal:           menuPrincipal,
		Auth:                identityMod.Authenticator(),
		RequireManageTables: superseded,
	})
	if err := customerMod.Init(ctx); err != nil {
		return nil, err
	}
	customerMod.Register(v1)

	// AI-Snap (RFC §9a.xiv, §10g): upload a menu photo → vision extract → owner review → publish
	// into the menu. Jobs live in Mongo; the vision provider is the global registry selection; the
	// action is plan-gated (RequireFeature(ai_snap)) via the subscription feature gate; publishing
	// goes through a one-way adapter into the menu module's authoring methods. Outbox events carry
	// extract/publish to the owner's screen.
	// AI-Snap is now ASYNC (RFC-002): CreateJob enqueues onto the Redis work queue and returns
	// `extracting`; the worker pops + runs the extraction through AIService (which owns provider
	// selection + hard validation + retry×3). The api process only needs the queue (to push) and
	// AIService is harmless to hold too; the actual extraction runs in cmd/worker.
	aiSvc := ai.NewService(registry, cfg.AI.MaxAttempts, log)
	aisnapQueue := queue.New(rc.Raw(), queueKeyAiSnap)
	aisnapMod := aisnap.New(aisnap.Deps{
		Col:         mc.Collection("aisnap_jobs"),
		RU:          ru,
		Log:         log,
		Currency:    cfg.Currency,
		AI:          aiSvc,
		Queue:       aisnapQueue,
		Gate:        subscriptionMod.Service,
		Publisher:   menuPublisher{authoring: menuMod.Authoring()},
		Outbox:      standaloneOutbox{pool: pg.Pool()},
		Principal:   menuPrincipal,
		Auth:        identityMod.Authenticator(),
		RequireEdit: superseded,
	})
	if err := aisnapMod.Init(ctx); err != nil {
		return nil, err
	}
	aisnapMod.Register(v1)

	// Uploads (FLAG-14 + sprint-008 §4A): the general "give me an upload URI" primitive. POST /uploads
	// is auth-only (any logged-in user) + rate-limited; POST /owner/uploads stays as an owner+edit-menus
	// alias for one release. Storage is the global registry selection (mock in dev, R2 in prod); bytes
	// go straight to storage, never through the API.
	//
	// The uploads limiter is keyed by authenticated user + IP: presigning mints a write capability, so
	// URL-minting is throttled (one user can't mint unbounded URLs by IP-hopping, and one tenant behind
	// a shared NAT can't exhaust another's budget). It reuses the public-endpoint limiter budget/window.
	uploadLimiter := httpx.NewRateLimiter(rc.Raw(), httpx.RateLimitConfig{
		Max:               cfg.RateLimitMax,
		Window:            cfg.RateLimitWindow,
		Prefix:            "rl:uploads",
		TrustedProxyCount: cfg.TrustedProxyCount,
	}, ru, log)
	uploadRateLimit := uploadLimiter.MiddlewareKeyedBy(func(c *gin.Context) string {
		if p, ok := identity.CurrentPrincipal(c); ok {
			return "u:" + p.UserID.String()
		}
		return ""
	})
	uploadMod := upload.New(upload.Deps{
		RU:          ru,
		Log:         log,
		Storage:     registry,
		Principal:   menuPrincipal,
		Auth:        identityMod.Authenticator(),
		RequireEdit: superseded,
		RateLimit:   uploadRateLimit,
	})
	if err := uploadMod.Init(); err != nil {
		return nil, err
	}
	uploadMod.Register(v1)

	// AI-Snap "Snap with your phone" (C-05): a 10-minute, token-scoped handoff so a phone can add photos to the
	// owner's AI-Snap job without logging in. Public phone routes are per-IP rate limited.
	snapPhoneMod := snapphone.New(snapphone.Deps{
		Drafts: aisnapMod.Drafts(),
		Redis:  rc.Raw(), Presigner: uploadMod, RU: ru, Principal: menuPrincipal,
		Auth: identityMod.Authenticator(), RequireOwner: superseded,
		PhoneBaseURL: getenvDefault("OWNER_BASE_URL", "https://owner.getservd.io"),
	})
	if err := snapPhoneMod.Init(); err != nil {
		return nil, err
	}
	snapPhoneMod.Register(v1, demoLimiter.Middleware())

	// Reports (RFC §10i): owner read-only roll-ups over orders/payments/calls, windowed by a range
	// (?range=today|7d|30d|90d|mtd or ?from=&to=&branch=). Owner + view-reports gated. Finance
	// figures that must tie to the money invariant read the ledger; these are operational views.
	reportMod := report.New(report.Deps{
		Pool:               pg.Pool(),
		RU:                 ru,
		Log:                log,
		Currency:           cfg.Currency,
		Principal:          menuPrincipal,
		Auth:               identityMod.Authenticator(),
		RequireViewReports: superseded,
		Export:             exportEngine, // report is the "report" producer; the controller drives the engine
	})
	// Register report as the "report" producer on the shared engine (api doesn't render, but the engine
	// needs the renderer registered to validate kinds + title jobs at request time).
	exportEngine.Register(report.ProducerKey, reportMod.Renderer())
	if err := reportMod.Init(ctx); err != nil {
		return nil, err
	}
	reportMod.Register(v1)

	// Admin console (RFC §7): a SEPARATE audience (aud:admin) with its own OTP login, permission
	// namespace, and operator table. It reuses the shared Issuer, OTP store, email provider, provider
	// registry, config store, and the payment/payout domain services through narrow seams — admin
	// NEVER posts to the ledger directly. It shares the audit log built above.
	adminLoginLimiter := httpx.NewRateLimiter(rc.Raw(), httpx.RateLimitConfig{
		Max:               cfg.RateLimitMax,
		Window:            cfg.RateLimitWindow,
		Prefix:            "rl:admin-login",
		TrustedProxyCount: cfg.TrustedProxyCount,
	}, ru, log)
	adminMod := admin.New(admin.Deps{
		Pool:           pg.Pool(),
		RU:             ru,
		Log:            log,
		Issuer:         issuer,
		Tokens:         adminTokens{issuer: issuer},
		OTP:            otpStore,
		Sender:         adminSender{reg: registry, log: log},
		OTPQueue:       otpQueue,
		Providers:      registry,
		Flags:          adminFlags{cfg: cfgStore},
		Money:          adminMoneyOps{payment: paymentMod, payout: payoutMod.Service},
		Audit:          auditLog,
		BootstrapEmail: cfg.AdminBootstrapEmail,
		BootstrapName:  cfg.AdminBootstrapName,
		LoginLimiter:   adminLoginLimiter.Middleware(),
	})
	if err := adminMod.Init(ctx); err != nil {
		return nil, err
	}
	adminMod.Register(v1)

	// Referral partner product (sprint 019 F2): a separate aud:partner principal with its own
	// sign-up/login/dashboard, an earnings wallet, and accrual on settled orders. Reuses the shared
	// OTP store + email sender (same as admin), the wallet reader/engine, and the admin gates for the
	// accrual-policy config routes.
	partnerRepo := partnermod.NewRepo(pg.Pool())
	partnerSvc := partnermod.NewService(
		partnerRepo,
		partnerTokens{issuer: issuer},
		otpStore,
		adminSender{reg: registry, log: log},
		partnerBalances{r: wallet.NewReader(pg.Pool())},
		cfg.Mail.SiteURL,
	).WithAccrual(partnerAttribution{pool: pg.Pool()}, partnerWalletPoster{}).
		WithAlerter(partnerAlerter{reg: registry, log: log})
	partnerPayoutSvc := partnermod.NewPayoutService(
		partnermod.NewPayoutRepo(pg.Pool()),
		registry,
		partnerBalances{r: wallet.NewReader(pg.Pool())},
	)
	partnerMod := partnermod.New(partnermod.Deps{
		RU:            ru,
		Log:           log,
		Issuer:        issuer,
		Service:       partnerSvc,
		PayoutService: partnerPayoutSvc,
		Sessions:      partnerRepo, // the repo satisfies SessionChecker (signed-in-devices sign-out)
		AuthAdmin:     adminMod.Authenticator(),
		RequireAdmin:  superseded,
		LoginLimiter:  adminLoginLimiter.Middleware(),
	})
	if err := partnerMod.Init(ctx); err != nil {
		return nil, err
	}
	partnerMod.Register(v1)
	// Partner attribution hook: the business sign-up path calls this when a ?ref code is present. Wired
	// here so identity doesn't import partner. (Signup-link-only attribution; a no-op for unknown codes.)
	_ = partnerSvc // Attribute(businessID, code) is exposed for the signup wiring (see RFC F2 §5.3).

	// Support tickets (C-07). Public create (per-IP rate-limited; works signed out and links the ticket to the user when a
	// token is present), the signed-in user's own conversations, and the team inbox (aud:admin + admin:support).
	teamInbox := cfg.Mail.TeamRecipients
	if len(teamInbox) == 0 {
		teamInbox = []string{"team@getservd.io"}
	}
	supportMod := support.New(support.Deps{
		Pool: pg.Pool(), RU: ru, Log: log,
		Email:          registry,
		TeamRecipients: teamInbox,
		AppURL:         getenvDefault("OWNER_BASE_URL", "https://owner.getservd.io"),
		AssetBase:      cfg.Mail.AssetBase,
		SiteURL:        cfg.Mail.SiteURL,
		Auth:           identityMod.Authenticator(),
		OptionalAuth:   identityMod.OptionalAuthenticator(),
		UserPrincipal: func(c *gin.Context) (uuid.UUID, uuid.UUID, bool) {
			p, ok := identity.CurrentPrincipal(c)
			if !ok || p.UserID == uuid.Nil {
				return uuid.Nil, uuid.Nil, false
			}
			return p.UserID, p.BusinessID, true
		},
		AdminAuth:      adminMod.Authenticator(),
		RequireSupport: superseded,
		AdminPrincipal: func(c *gin.Context) (support.Admin, bool) {
			p, ok := admin.CurrentAdmin(c)
			if !ok {
				return support.Admin{}, false
			}
			name := "Servd support"
			var n string
			if err := pg.Pool().QueryRow(c.Request.Context(), `SELECT COALESCE(NULLIF(name, ''), email) FROM admin_users WHERE id = $1`, p.AdminID).Scan(&n); err == nil && n != "" {
				name = n
			}
			return support.Admin{ID: p.AdminID, Name: name}, true
		},
	})
	if err := supportMod.Init(ctx); err != nil {
		return nil, err
	}
	supportMod.Register(v1, demoLimiter.Middleware())

	// Wallet HTTP surface (sprint 015 §9/§10): the admin money console (Servd's own balances, a wallet
	// directory by servd_account_number, a wallet's journal feed, an audited top-up from platform_funding,
	// and freeze) + the owner Finance wallet read (available/pending). The posting engine + Reader are
	// separate seams the money modules already use directly; this mounts only the read/admin routes. Admin
	// routes reuse the admin module's auth + the admin:money permission; the owner route uses identity's
	// authenticator. Built AFTER admin so its auth middleware is available.
	walletMod := wallet.New(wallet.Deps{
		Pool:              pg.Pool(),
		RU:                ru,
		Currency:          cfg.Currency,
		Log:               log,
		AdminAuth:         adminMod.Authenticator(),
		RequireAdminMoney: superseded,
		OwnerAuth:         identityMod.Authenticator(),
		RequireOwner:      superseded,
		PinGuard:          payoutMod.PinGuard,
		HasPin:            payoutMod.HasPin,
		OwnerPrincipal: func(c *gin.Context) (string, bool) {
			p, ok := identity.CurrentPrincipal(c)
			if !ok {
				return "", false
			}
			return p.BusinessID.String(), true
		},
	})
	if err := walletMod.Init(ctx); err != nil {
		return nil, err
	}
	walletMod.Register(v1)

	// --- realtime: one authenticated SSE endpoint (RFC §8a). A connected owner/staff client
	// subscribes to its business stream and, when the token is branch-scoped, that branch too. The
	// worker process publishes to these channels by draining the outbox through the SSE dispatcher;
	// the api process only subscribes. Guest streams (table/order scoped) are opened on the guest
	// routes in later phases. ---
	hub := sse.NewHub(rc.Raw(), log)
	// StreamAuthenticator (not the plain Authenticator) so a browser's native EventSource — which
	// can't set an Authorization header — can authenticate via ?token=<access> on the URL (FLAG-07).
	// A header still wins when present.
	v1.GET("/stream", identityMod.StreamAuthenticator(), cosmos.RequireAny(catalogue.PermRealtimeOrders, catalogue.PermRealtimeCalls, catalogue.PermRealtimePayments, catalogue.PermRealtimePayouts, catalogue.PermRealtimeBilling, catalogue.PermRealtimeTeam), func(c *gin.Context) {
		p, ok := identity.CurrentPrincipal(c)
		if !ok {
			ru.FailCode(c, codes.Unauthorized)
			return
		}
		keys := []string{"business:" + p.BusinessID.String()}
		if p.BranchScope != "" {
			keys = append(keys, "branch:"+p.BranchScope)
		}
		hub.StreamFiltered(c, realtimeAllow(c), keys...)
	})

	return s, nil
}

// BuildWorkerOutboxDispatcher is the worker's outbox dispatcher: OTP-delivery events go to the OTP
// mailer (reads the live code from Redis, sends via the active provider); everything else goes to
// the SSE fan-out as before.
func BuildWorkerOutboxDispatcher(pool *pgxpool.Pool, rdb *goredis.Client, reg *providers.Registry, sse outbox.Dispatcher, cfg config.Config, log *slog.Logger) outbox.Dispatcher {
	// email.send events render + send a designed transactional email (sprint 019 F4), idempotent via
	// transactional_email_log. The dispatcher handles its own kind and forwards everything else to the
	// payout-alert → SSE chain. Wrapping keeps a mail failure from ever re-firing the SSE event.
	txCfg := TxConfig(cfg.Mail)
	// Default chain (non-email.send, non-OTP): add-a-branch copy → billing emails → payout alerts → SSE.
	// lifecycleemails enqueues email.send events (idempotent via the sent-log), which the routing
	// dispatcher handles.
	defaultChain := lifecycleemails.New(pool, payoutalerts.New(pool, reg, sse, log), txCfg, log)
	// sprint 021 D6: the menu/tables deep-copy for add-a-branch (identity.business.copy_requested).
	copyChain := businesscopy.NewDispatcher(businesscopy.New(pool), defaultChain, log)
	emailChain := transactional.NewRoutingDispatcher(
		transactional.NewDispatcher(pool, txEmailSenders{reg}, txCfg, log),
		copyChain,
	)
	return otpdelivery.Mux{
		OTP:     otpdelivery.NewDispatcher(auth.NewOTPStore(rdb), reg, cfg.Mail.AssetBase, cfg.Mail.SiteURL, cfg.Mail.AccountsURL, log),
		Default: emailChain,
	}
}

// TxConfig maps the mail config (asset host, marketing site + per-app base URLs) into the
// transactional email Config every dispatcher uses to build correct, app-targeted links
// (hosting/domains.md). Kept in one place so the api and worker build identical link targets.
func TxConfig(mc config.MailConfig) transactional.Config {
	return transactional.Config{
		AssetBase:   mc.AssetBase,
		SiteURL:     mc.SiteURL,
		OwnerURL:    mc.OwnerURL,
		AccountsURL: mc.AccountsURL,
		AdminURL:    mc.AdminURL,
		WaiterURL:   mc.WaiterURL,
		KitchenURL:  mc.KitchenURL,
		PartnerURL:  mc.PartnerURL,
		GuestURL:    mc.GuestURL,
	}
}

// txEmailSenders adapts the provider registry to transactional.SenderResolver/Sender so the
// transactional package never imports providers (which would cycle via the OTP body).
type txEmailSenders struct{ reg *providers.Registry }

func (t txEmailSenders) ResolveEmailSender(ctx context.Context) (transactional.Sender, error) {
	em, err := t.reg.Email(ctx)
	if err != nil {
		return nil, err
	}
	return txEmailSender{em}, nil
}

type txEmailSender struct{ em providers.Emailer }

func (s txEmailSender) Name() string { return s.em.Name() }
func (s txEmailSender) Send(ctx context.Context, m transactional.Mail) error {
	return s.em.SendEmail(ctx, providers.Email{To: m.To, Subject: m.Subject, HTML: m.HTML, Text: m.Text})
}

// BuildWorkerProviders assembles the SAME global provider registry the api process uses, for the
// worker process (RFC §6e, §6h): the renewal scheduler and payout executor resolve the active
// payment provider through it. The worker owns its own configstore over its own pool+redis; the
// selection semantics (global, config-driven) are identical to the api's.
func BuildWorkerProviders(pool *pgxpool.Pool, rdb *goredis.Client, cfg config.Config, log *slog.Logger) *providers.Registry {
	cfgStore := configstore.New(pool, rdb, 60*time.Second)
	return buildProviders(cfgStore, cfg, log)
}

// BuildWorkerAiSnap assembles the worker-side AI-Snap service (RFC-002 §3f): it runs extraction popped
// from the queue, so it needs the Mongo job collection, the registry-backed AIService (provider +
// validation + retry), and the standalone Postgres outbox (to emit the extract/fail SSE event). The
// request-only seams (queue / gate / publisher) are nil — RunExtraction never touches them. Returns
// the WorkerService surface the consumer loop calls.
func BuildWorkerAiSnap(pool *pgxpool.Pool, mc *mongo.Client, reg *providers.Registry, cfg config.Config, log *slog.Logger) aisnap.WorkerService {
	aiSvc := ai.NewService(reg, cfg.AI.MaxAttempts, log)
	return aisnap.NewService(
		aisnap.NewMongoRepo(mc.Collection("aisnap_jobs")), aiSvc, nil, nil, nil,
		standaloneOutbox{pool: pool}, cfg.Currency, log,
	).WithVerifyPrices(os.Getenv("AISNAP_VERIFY_PRICES") != "false") // second-pass price check, default ON
}

// AiSnapQueue binds the worker's consumer to the same Redis list the api pushes to.
func AiSnapQueue(rdb *goredis.Client) *queue.Queue { return queue.New(rdb, queueKeyAiSnap) }

// BuildWorkerExport assembles the worker-side export engine (internal/platform/exportjob, note-01 #11)
// and registers every producer's renderer on it. The worker pops a job, the engine resolves the
// producer's Renderer, renders the artifact, stores it to the active object store, presigns a download
// URL, and (best-effort) emails the requester. The Queue seam is nil — Run is pop-driven and never
// enqueues. New producers register one more line here.
func BuildWorkerExport(pool *pgxpool.Pool, mc *mongo.Client, reg *providers.Registry, cfg config.Config, log *slog.Logger) *exportjob.Service {
	engine := exportjob.New(exportjob.Deps{
		Repo:    exportjob.NewRepo(pool),
		Storage: reg,
		Mailer:  reg,
		BaseURL: cfg.Mail.SiteURL,
		Log:     log,
	})
	// Producers — one Register per export-producing feature. The worker renders, so each producer is
	// built with just the seams its Renderer needs (no HTTP/auth/queue).
	reportMod := report.New(report.Deps{Pool: pool, Log: log, Currency: cfg.Currency})
	engine.Register(report.ProducerKey, reportMod.Renderer())

	businessMod := business.New(business.Deps{Pool: pool, Audit: audit.New(mc.Collection(audit.Collection()))})
	engine.Register(business.ProducerKey, businessMod.Renderer())

	return engine
}

// ExportQueue binds the worker's consumer to the same Redis list the api pushes to.
func ExportQueue(rdb *goredis.Client) *queue.Queue { return queue.New(rdb, queueKeyExport) }

// buildProviders assembles the global provider registry: every capability gets its scriptable
// mock registered under "mock", plus the real impls that exist today (Resend email). Which impl
// is active is decided at call time by the config store (seeded to mock/mock/resend/mock in the
// platform-foundation migration). Swapping a provider is a config write, not a redeploy (RFC §4f).
func buildProviders(cfgStore *configstore.Store, cfg config.Config, log *slog.Logger) *providers.Registry {
	reg := providers.NewRegistry(cfgStore)
	// mocks — always available, selected by default in dev
	mockEmail := providers.NewMockEmail(log)
	reg.RegisterOtp("mock", providers.NewMockOtp(log))
	reg.RegisterEmail("mock", mockEmail)
	reg.RegisterPayment("mock", providers.NewMockPayment(log))
	reg.RegisterAI("mock", providers.NewMockAI(log))
	reg.RegisterStorage("mock", providers.NewMockStorage(log))

	// GeoIP (sprint 019 F4): sign-in location for the devices list + the new-sign-in email. Default
	// "noop" (no IP leaves the building). "mock" (scripted) + "ipapi" (hosted ip-api.com) are available
	// for an admin to switch to live via config_entries provider.geoip. ipapi sends the IP to a third
	// party, so it is deliberately opt-in, never the default.
	reg.RegisterGeo("noop", geoip.NewNoop(log))
	reg.RegisterGeo("mock", geoip.NewMock(""))
	reg.RegisterGeo("ipapi", geoip.NewIPAPI(""))

	// Real payment providers (RFC §6a: Payshiga-first, Paystack alternate). Each registers ONLY when
	// its key is present — a deploy without keys keeps "mock" the sole payment impl and the active
	// selection. With a key present, an admin can switch provider.payment to it live (RFC §7). Keys
	// come from env/Brimble, never a tracked file. Settlement is poll-first regardless of provider.
	if p, ok := providers.NewPayshiga(providers.PayshigaConfig{
		APIKey: cfg.Payment.PayshigaAPIKey, BaseURL: cfg.Payment.PayshigaBaseURL,
		WebhookSecret: cfg.Payment.PayshigaWebhookSecret, CallbackURL: cfg.Payment.CallbackURL,
	}, log); ok {
		reg.RegisterPayment("payshiga", p)
		log.Info("payment provider registered", "name", "payshiga")
	}
	if p, ok := providers.NewPaystack(providers.PaystackConfig{
		SecretKey: cfg.Payment.PaystackSecretKey, BaseURL: cfg.Payment.PaystackBaseURL,
		WebhookSecret: cfg.Payment.PaystackWebhookSecret, CallbackURL: cfg.Payment.CallbackURL,
	}, log); ok {
		reg.RegisterPayment("paystack", p)
		log.Info("payment provider registered", "name", "paystack")
	}
	// Bachs (hosted checkout + product catalog). Registers only when BOTH its key and its one
	// dashboard product id are present; otherwise it stays out of the registry entirely. BaseURL is
	// normally empty — the key prefix (sk_sandbox_/sk_live_) picks sandbox vs production. SuccessURL
	// reuses the shared payment callback. Settlement is poll-first (VerifyCharge on the checkout_id).
	if p, ok := providers.NewBachs(providers.BachsConfig{
		APIKey: cfg.Payment.BachsAPIKey, ProductID: cfg.Payment.BachsProductID,
		BaseURL: cfg.Payment.BachsBaseURL, WebhookSecret: cfg.Payment.BachsWebhookSecret,
		SuccessURL: cfg.Payment.CallbackURL,
	}, log); ok {
		reg.RegisterPayment("bachs", p)
		log.Info("payment provider registered", "name", "bachs")
	}

	// Real file storage (Cloudflare R2 behind BlobStorage, S3-compatible via the AWS SDK). Registers
	// ONLY when its config is complete (credentials + bucket + public base + a resolvable endpoint);
	// otherwise "mock" stays the sole storage impl and the active selection, so a deploy without keys
	// boots clean. To go live: set the R2 env keys + flip provider.storage → "r2" from the admin
	// console (the "storage" capability is already switchable). Fully reversible.
	if s, ok := providers.NewR2Storage(providers.R2Config{
		AccountID: cfg.Storage.R2AccountID, AccessKeyID: cfg.Storage.R2AccessKeyID,
		SecretAccessKey: cfg.Storage.R2SecretKey, Bucket: cfg.Storage.R2Bucket,
		PublicBaseURL: cfg.Storage.R2PublicBaseURL, Endpoint: cfg.Storage.R2Endpoint,
	}, log); ok {
		reg.RegisterStorage("r2", s)
		log.Info("storage provider registered", "name", "r2")
	}

	// Real AI provider (Anthropic, tool-use/forced JSON behind the AIProvider seam, RFC-002). Registers
	// ONLY when ANTHROPIC_API_KEY is present; otherwise "mock" stays the sole + active AI impl so dev/CI
	// run keyless with the deterministic two-dish output. To go live: set the key + flip provider.ai →
	// "anthropic" from the admin console. All AI work runs async on the worker and is hard-validated +
	// retried (max AI_MAX_ATTEMPTS) by AIService before a job can fail. Fully reversible.
	if a, ok := providers.NewAnthropicAI(providers.AnthropicConfig{
		APIKey: cfg.AI.AnthropicAPIKey, Model: cfg.AI.AnthropicModel, BaseURL: cfg.AI.AnthropicBaseURL,
	}, log); ok {
		reg.RegisterAI("anthropic", a)
		log.Info("ai provider registered", "name", "anthropic")
	}

	// The "email" OTP sender delivers the login/signup code as a real email, reusing whichever
	// Emailer is active rather than a second integration. It is ALWAYS registered (the seeded default
	// is provider.otp="email") so that selection always resolves — backed by the real Resend emailer
	// when a mail key is present, otherwise by the mock emailer, which logs the send. This means a
	// missing mail key degrades OTP to a logged (dev) send instead of failing auth outright by leaving
	// "email" unregistered.
	var otpEmailer providers.Emailer = mockEmail
	if cfg.Mail.Enabled() {
		resend := providers.NewResendEmailer(cfg.Mail.ResendAPIKey, cfg.Mail.From, log)
		reg.RegisterEmail("resend", resend)
		otpEmailer = resend
	}
	// Dev/test capture provider: writes every rendered email to MAIL_CAPTURE_DIR instead of sending.
	// Selected only when the dir is set (never in prod). When active it also backs OTP email so the
	// whole designed set — including 01/19 — is captured for local link QA.
	if cap, ok := providers.NewCaptureEmailer(cfg.Mail.CaptureDir, log); ok {
		reg.RegisterEmail("capture", cap)
		otpEmailer = cap
		log.Info("mail provider: capture (writing emails to disk)", "dir", cfg.Mail.CaptureDir)
	}
	reg.RegisterOtp("email", providers.NewEmailOtpSender(otpEmailer, cfg.Mail.AssetBase, cfg.Mail.SiteURL, cfg.Mail.AccountsURL, log))
	return reg
}

// buildNotifier selects the email provider from config. Resend when a key is present; otherwise
// a noop sender that only logs — so a missing mail key degrades gracefully and never blocks boot
// or a booking. Swapping providers later is a change HERE and nowhere else.
func buildNotifier(cfg config.Config, log *slog.Logger) lead.BookingNotifier {
	mc := cfg.Mail
	var sender notify.Sender
	if mc.Enabled() {
		sender = notify.NewResend(mc.ResendAPIKey)
		log.Info("mail provider: resend", "from", mc.From, "team", mc.TeamRecipients)
	} else {
		sender = notify.NewNoop(log)
		log.Warn("mail provider: noop (no RESEND_API_KEY) — booking emails will be logged, not sent")
	}
	return notify.New(sender, notify.Config{
		From:           mc.From,
		TeamRecipients: mc.TeamRecipients,
		ReplyTo:        mc.ReplyTo,
		AssetBase:      mc.AssetBase,
		SiteURL:        mc.SiteURL,
	}, log)
}

// healthz is the Brimble health probe (RFC §11b.iii): cheap, pings Mongo + Redis so a dead
// dependency shows up. Mongo unreachable is degraded (503); Redis unreachable is reported but
// does NOT fail health, because rate limiting fails open — the service still books demos.
func (s *Server) healthz(c *gin.Context) {
	status := http.StatusOK
	pgState := "ok"
	if err := s.pg.Ping(c.Request.Context()); err != nil {
		status = http.StatusServiceUnavailable
		pgState = "unreachable"
	}
	mongoState := "ok"
	if err := s.mongo.Ping(c.Request.Context()); err != nil {
		status = http.StatusServiceUnavailable
		mongoState = "unreachable"
	}
	redisState := "ok"
	if err := s.redis.Ping(c.Request.Context()); err != nil {
		redisState = "unreachable" // HTTP stays 200 (the limiter fails open) but the body says degraded so monitors can alarm
	}
	c.JSON(status, gin.H{
		"status":   map[bool]string{true: "ok", false: "degraded"}[status == http.StatusOK && redisState == "ok"],
		"postgres": pgState,
		"mongo":    mongoState,
		"redis":    redisState,
	})
}

// --- menu module seam adapters (one-way deps, defined here at the composition root) ---

// tokenResolver adapts identity.Service.ResolveTableToken to menu.TokenResolver.
type tokenResolver struct {
	svc  identity.Service
	pool *pgxpool.Pool
}

func (t tokenResolver) Resolve(ctx context.Context, token string) (menu.GuestScope, bool) {
	res := t.svc.ResolveTableToken(ctx, token)
	if !res.IsOk() {
		return menu.GuestScope{}, false
	}
	v := res.Value()
	scope := menu.GuestScope{BusinessID: v.BusinessID, BranchID: v.BranchID, TableID: v.TableID}
	// best-effort: the table's "ask for the guest's name" gate (note-2 #42). A failed read just leaves it off.
	var requireName bool
	if err := t.pool.QueryRow(ctx, `SELECT require_guest_name FROM tables WHERE id = $1`, v.TableID).Scan(&requireName); err == nil {
		scope.RequireGuestName = requireName
	}
	// best-effort display data for the guest header: the table's label and the branch's area.
	var bstatus string
	if err := t.pool.QueryRow(ctx, `SELECT status FROM businesses WHERE id = $1`, v.BusinessID).Scan(&bstatus); err == nil {
		scope.BusinessSuspended = bstatus != "active"
	}
	var label, tstatus string
	if err := t.pool.QueryRow(ctx, `SELECT label, status FROM tables WHERE id = $1`, v.TableID).Scan(&label, &tstatus); err == nil {
		scope.TableLabel = label
		scope.TablePaused = tstatus == "paused"
	}
	var lga, state, address *string
	if err := t.pool.QueryRow(ctx, `SELECT lga, state, address FROM branches WHERE id = $1`, v.BranchID).Scan(&lga, &state, &address); err == nil {
		scope.BranchLocation = joinLocation(lga, state)
		if address != nil {
			scope.BranchAddress = strings.TrimSpace(*address)
		}
	}
	return scope, true
}

// joinLocation renders a branch's "area, state" line ("Bodija, Ibadan"), skipping blanks.
func joinLocation(parts ...*string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != nil && strings.TrimSpace(*p) != "" {
			out = append(out, strings.TrimSpace(*p))
		}
	}
	return strings.Join(out, ", ")
}

// businessInfo adapts business.Service.GetBusiness to menu.BusinessInfo.
type businessInfo struct{ svc business.Service }

func (b businessInfo) NameAndCurrency(ctx context.Context, businessID uuid.UUID) (string, string, bool) {
	res := b.svc.GetBusiness(ctx, businessID)
	if !res.IsOk() {
		return "", "", false
	}
	v := res.Value()
	return v.Name, v.Currency, true
}

// LogoURL adapts business.Service.GetBusiness to the menu module's optional logo seam (guest header).
func (b businessInfo) LogoURL(ctx context.Context, businessID uuid.UUID) *string {
	res := b.svc.GetBusiness(ctx, businessID)
	if !res.IsOk() {
		return nil
	}
	return res.Value().LogoURL
}

// Timezone adapts business.Service.GetBusiness to the menu module's optional timezone seam, so a
// menu's schedule is evaluated in the restaurant's local time.
func (b businessInfo) Timezone(ctx context.Context, businessID uuid.UUID) (string, bool) {
	res := b.svc.GetBusiness(ctx, businessID)
	if !res.IsOk() || res.Value().Timezone == "" {
		return "", false
	}
	return res.Value().Timezone, true
}

// GuestPrefs adapts business.Service.Preferences to menu.BusinessInfo (#30), exposing the guest-facing
// flags to the guest menu builder. A read error ⇒ ok=false, so the menu falls back to its defaults.
func (b businessInfo) GuestPrefs(ctx context.Context, businessID uuid.UUID) (bool, bool, bool, int, bool, bool) {
	p, err := b.svc.Preferences(ctx, businessID)
	if err != nil {
		return true, true, true, 10, false, false
	}
	return p.ShowPrepTimes, p.ShowSoldOut, p.TipsEnabled, p.DefaultTipPercent, p.ShowPricesWithTaxIncluded, true
}

// --- order module seam adapters (one-way deps, defined here at the composition root) ---

// orderPricer adapts menu.Service.PriceLine to order.Pricer. The order module prices + snapshots
// every line through this; it never imports the menu module's wider surface.
type orderPricer struct{ svc menu.Service }

func (p orderPricer) Price(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, tableID *uuid.UUID, itemID uuid.UUID, variationID *uuid.UUID, sideIDs []uuid.UUID) (order.PricedLine, error) {
	res, err := p.svc.PriceLine(ctx, businessID, branchID, menu.PriceLineReq{
		ItemID: itemID, VariationID: variationID, SideIDs: sideIDs, TableID: tableID,
	})
	if err != nil {
		return order.PricedLine{}, err
	}
	return order.PricedLine{
		ItemName:       res.ItemName,
		VariationLabel: res.VariationLabel,
		SideLabels:     res.SideLabels,
		UnitPriceMinor: res.UnitPriceMinor,
		Available:      res.Available,
		Reason:         res.Reason,
	}, nil
}

// orderTaxer adapts tax.Service.ComputeForOrder to order.Taxer, marshalling the frozen lines to the
// JSON the order stores verbatim in order.tax_lines.
type orderTaxer struct{ svc tax.Service }

func (t orderTaxer) Compute(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, subtotalMinor int64, currency string, orderType string) (order.TaxResult, error) {
	cur := money.Currency(currency)
	comp, err := t.svc.ComputeForOrder(ctx, businessID, branchID, money.New(subtotalMinor, cur), tax.OrderType(orderType))
	if err != nil {
		return order.TaxResult{}, err
	}
	raw, err := json.Marshal(comp.Lines)
	if err != nil {
		return order.TaxResult{}, err
	}
	return order.TaxResult{TaxTotalMinor: comp.TaxTotal.Amount(), RawLines: string(raw)}, nil
}

// orderTokens adapts identity.Service.ResolveTableToken to order.TokenResolver.
type orderTokens struct {
	svc  identity.Service
	pool *pgxpool.Pool
}

func (t orderTokens) Resolve(ctx context.Context, token string) (order.GuestScope, bool) {
	res := t.svc.ResolveTableToken(ctx, token)
	if !res.IsOk() {
		return order.GuestScope{}, false
	}
	v := res.Value()
	scope := order.GuestScope{BusinessID: v.BusinessID, BranchID: v.BranchID, TableID: v.TableID}
	if t.pool != nil {
		var requireName bool
		if err := t.pool.QueryRow(ctx, `SELECT require_guest_name FROM tables WHERE id = $1`, v.TableID).Scan(&requireName); err == nil {
			scope.RequireGuestName = requireName
		}
	}
	return scope, true
}

// --- call module seam adapter ---

// callTokens adapts identity.Service.ResolveTableToken to call.TokenResolver, enriching the scope
// with the table's area (one indexed lookup) so call.created routes to the waiters covering it.
type callTokens struct {
	svc  identity.Service
	pool *pgxpool.Pool
}

func (t callTokens) Resolve(ctx context.Context, token string) (call.GuestScope, bool) {
	res := t.svc.ResolveTableToken(ctx, token)
	if !res.IsOk() {
		return call.GuestScope{}, false
	}
	v := res.Value()
	scope := call.GuestScope{BusinessID: v.BusinessID, BranchID: v.BranchID, TableID: v.TableID}
	// best-effort area lookup; a table with no area still raises a (branch-wide) call.
	var areaID pgtype.UUID
	if err := t.pool.QueryRow(ctx, `SELECT area_id FROM tables WHERE id = $1`, v.TableID).Scan(&areaID); err == nil && areaID.Valid {
		a := uuid.UUID(areaID.Bytes)
		scope.AreaID = &a
	}
	return scope, true
}

// --- payment module seam adapters ---

// paymentOrders adapts order.Service.LookupForPayment to payment.OrderLookup.
type paymentOrders struct{ svc order.Service }

func (p paymentOrders) Lookup(ctx context.Context, businessID, orderID uuid.UUID) (payment.OrderInfo, bool, error) {
	info, found, err := p.svc.LookupForPayment(ctx, businessID, orderID)
	if err != nil || !found {
		return payment.OrderInfo{}, found, err
	}
	return payment.OrderInfo{
		ID: info.ID, BusinessID: info.BusinessID, BranchID: info.BranchID,
		TotalMinor: info.TotalMinor, Currency: info.Currency, PaymentState: info.PaymentState, Status: info.Status,
	}, true, nil
}

// paymentGuestOrders adapts order.Service.ResolveGuestOrder to payment.GuestOrderLookup (FLAG-23):
// a guest's (tableToken, ref) → the same OrderInfo, guarded to the token's business + table.
type paymentGuestOrders struct{ svc order.Service }

func (p paymentGuestOrders) ResolveGuestOrder(ctx context.Context, token, ref string) (payment.OrderInfo, bool, error) {
	info, found, err := p.svc.ResolveGuestOrder(ctx, token, ref)
	if err != nil || !found {
		return payment.OrderInfo{}, found, err
	}
	return payment.OrderInfo{
		ID: info.ID, BusinessID: info.BusinessID, BranchID: info.BranchID,
		TotalMinor: info.TotalMinor, Currency: info.Currency, PaymentState: info.PaymentState, Status: info.Status,
	}, true, nil
}

// tableOccupancy adapts order.Service.OpenSessionsForBusiness to tablemod.OccupancyLookup, so the
// owner Tables list can show live occupancy (hide "open for walk-in" on an open table) without the
// table module importing order. One-way seam, same shape adapted across the boundary.
type tableOccupancy struct{ svc order.Service }

func (t tableOccupancy) OpenSessionsForBusiness(ctx context.Context, businessID uuid.UUID) (map[uuid.UUID]tablemod.Occupancy, error) {
	src, err := t.svc.OpenSessionsForBusiness(ctx, businessID)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]tablemod.Occupancy, len(src))
	for tableID, o := range src {
		out[tableID] = tablemod.Occupancy{SessionID: o.SessionID, SeatedCount: o.SeatedCount, OpenedAt: o.OpenedAt}
	}
	return out, nil
}

// orderTables adapts the table module's scoped Get to order.TableResolver, so the staff
// order-placement path can verify a waiter's chosen table belongs to their business and learn its
// branch — without order importing table. One-way seam, resolved at the composition root.
type orderTables struct{ svc tablemod.Resolver }

func (o orderTables) ResolveTable(ctx context.Context, businessID, tableID uuid.UUID) (uuid.UUID, bool) {
	res := o.svc.Get(ctx, businessID, tableID)
	if !res.IsOk() {
		return uuid.Nil, false
	}
	branchID, err := uuid.Parse(res.Value().BranchID)
	if err != nil {
		return uuid.Nil, false
	}
	return branchID, true
}

// orderPrefs adapts business.Service.Preferences to order.PrefsReader (#30), handing the order module
// only the two placement-relevant fields. A read error degrades to "no auto-accept, default prep" so
// placement never fails on a settings hiccup. One-way seam; order never imports business.
type orderPrefs struct{ svc business.Service }

func (o orderPrefs) OrderPrefs(ctx context.Context, businessID uuid.UUID) (bool, int) {
	p, err := o.svc.Preferences(ctx, businessID)
	if err != nil {
		return false, 0
	}
	return p.AutoAccept, p.TargetPrepMinutes
}

// orderStatus adapts the business tenancy-status query to order.StatusReader (AD2-F1), so a suspended
// business can't take new orders — on the UNAUTHENTICATED guest path too, where the money-route
// suspension middleware (which needs a principal) can't reach. It reads status straight from Postgres
// via db.GetBusinessStatus, exactly as newSuspensionGate does, so order never imports business. Unlike
// the money gate, placement fails OPEN on an error (returns the error to the service, which does not
// block) — see order.service.placeInScope for the rationale.
type orderStatus struct{ q *db.Queries }

func (o orderStatus) ActiveStatus(ctx context.Context, businessID uuid.UUID) (string, error) {
	return o.q.GetBusinessStatus(ctx, businessID)
}

// mongoRawCapture stores a provider's raw webhook body to Mongo before processing (RFC §6f.ii).
// Best-effort: a capture failure is logged, never fatal — the webhook must still be acked.
type mongoRawCapture struct {
	mc  *mongo.Client
	log *slog.Logger
}

func (m mongoRawCapture) Capture(ctx context.Context, provider string, raw []byte, headers map[string]string) {
	doc := map[string]any{
		"provider":  provider,
		"raw":       string(raw),
		"headers":   headers,
		"capt:asof": time.Now().UTC(),
	}
	if _, err := m.mc.Collection("webhook_captures").InsertOne(ctx, doc); err != nil {
		m.log.Warn("webhook raw-capture failed", "provider", provider, "err", err.Error())
	}
}

// --- aisnap module seam adapters ---

// menuPublisher adapts the menu module's Authoring surface (ServiceResult-returning create methods)
// to aisnap.MenuPublisher (plain value/error). EnsureGroup always creates a fresh "AI-Snap import"
// group when none is targeted, keeping the import isolated and easy to discard.
type menuPublisher struct{ authoring menu.Authoring }

func (p menuPublisher) EnsureGroup(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, groupID *uuid.UUID, name string) (uuid.UUID, error) {
	if groupID != nil {
		return *groupID, nil
	}
	var branchStr *string
	if branchID != nil {
		s := branchID.String()
		branchStr = &s
	}
	groupName := strings.TrimSpace(name)
	if groupName == "" {
		groupName = "AI-Snap import"
	}
	res := p.authoring.CreateGroup(ctx, businessID, menu.GroupInput{Name: groupName, BranchID: branchStr})
	if !res.IsOk() {
		return uuid.UUID{}, errors.New(res.Failure().Code.Identity)
	}
	return uuid.Parse(res.Value().ID)
}

func (p menuPublisher) CreateCategory(ctx context.Context, businessID, groupID uuid.UUID, name string) (uuid.UUID, error) {
	res := p.authoring.CreateCategory(ctx, businessID, groupID, menu.CategoryInput{Name: name, Visible: true})
	if !res.IsOk() {
		return uuid.UUID{}, errors.New(res.Failure().Code.Identity)
	}
	return uuid.Parse(res.Value().ID)
}

func (p menuPublisher) CreateItem(ctx context.Context, businessID, groupID, categoryID uuid.UUID, name string, priceMinor int64) (aisnap.PublishedItem, error) {
	price := priceMinor
	res := p.authoring.CreateItem(ctx, businessID, groupID, menu.ItemInput{
		CategoryID: categoryID.String(), Name: name, Status: "available", BasePriceMinor: &price,
	})
	if !res.IsOk() {
		return aisnap.PublishedItem{}, errors.New(res.Failure().Code.Identity)
	}
	return aisnap.PublishedItem{ID: res.Value().ID, Name: res.Value().Name}, nil
}

// standaloneOutbox enqueues an SSE event in its own short transaction. AI-Snap's writes are in
// Mongo, so unlike the SQL modules it can't fold the enqueue into the same tx as its state change;
// it enqueues separately (at-least-once delivery; a dropped enqueue only costs a live update, not
// correctness — the job state is the source of truth in Mongo).
type standaloneOutbox struct{ pool *pgxpool.Pool }

func (o standaloneOutbox) Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error {
	tx, err := o.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := outbox.Enqueue(ctx, tx, kind, businessID, branchID, payload); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// --- admin module seam adapters (one-way deps, defined here at the composition root) ---

// adminTokens mints an aud:admin access token from the shared Issuer. The admin module never
// touches the signing secret — it holds only this interface.
// --- referral partner (sprint 019 F2) composition-root adapters ---

type partnerTokens struct{ issuer *auth.Issuer }

func (t partnerTokens) MintPartner(partnerID uuid.UUID) (string, int64, error) {
	tok, exp, err := t.issuer.Mint(auth.Claims{UserID: partnerID, Audience: auth.AudPartner})
	if err != nil {
		return "", 0, err
	}
	return tok, exp.Unix(), nil
}

// partnerBalances adapts the wallet Reader to the partner module's Balances seam (a partner's
// available earnings).
type partnerBalances struct{ r *wallet.Reader }

func (b partnerBalances) OwnerAvailable(ctx context.Context, partnerID uuid.UUID, cur money.Currency) (money.Money, error) {
	return b.r.OwnerBalance(ctx, wallet.Partner(partnerID), wallet.KindAvailable, cur)
}

// partnerAttribution answers "who referred this business and when did it join?" over the businesses row.
type partnerAttribution struct{ pool *pgxpool.Pool }

func (a partnerAttribution) Referral(ctx context.Context, businessID uuid.UUID) (uuid.UUID, time.Time, bool, error) {
	q := db.New(a.pool)
	biz, err := q.GetBusiness(ctx, businessID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, time.Time{}, false, nil
		}
		return uuid.Nil, time.Time{}, false, err
	}
	if !biz.ReferredByPartnerID.Valid {
		return uuid.Nil, time.Time{}, false, nil
	}
	return biz.ReferredByPartnerID.Bytes, biz.CreatedAt, true, nil
}

// partnerWalletPoster posts a balanced accrual from the platform earnings into a partner's available
// wallet, inside the settlement tx. The engine is stateless (a singleton).
type partnerWalletPoster struct{}

func (partnerWalletPoster) CreditPartnerFromPlatform(ctx context.Context, tx pgx.Tx, partnerID uuid.UUID, amount money.Money, orderID uuid.UUID) error {
	plat := wallet.Platform()
	ptnr := wallet.Partner(partnerID)
	_, err := wallet.NewEngine().Post(ctx, tx, wallet.Spec{
		Kind:           wallet.JKindFee,
		IdempotencyKey: "partner-accrual:" + orderID.String(),
		Memo:           "referral partner accrual",
		OrderID:        &orderID,
		Lines: []wallet.Entry{
			wallet.Debit(plat, wallet.KindAvailable, amount),
			wallet.Credit(ptnr, wallet.KindAvailable, amount),
		},
	})
	return err
}

// partnerAlerter sends the new-device login alert (Settings → Security "Login alerts") through the
// globally-selected email provider. Best-effort: a send failure never blocks login.
type partnerAlerter struct {
	reg *providers.Registry
	log *slog.Logger
}

func (a partnerAlerter) NewDeviceLogin(ctx context.Context, email, name, deviceLabel, location string) error {
	em, err := a.reg.Email(ctx)
	if err != nil {
		return err
	}
	where := ""
	if location != "" {
		where = " from " + location
	}
	greeting := "there"
	if name != "" {
		greeting = name
	}
	return em.SendEmail(ctx, providers.Email{
		To:      []string{email},
		Subject: "New sign-in to your Servd partner account",
		Text: "Hi " + greeting + ",\n\nYour Servd partner account was just used to sign in on a new device: " +
			deviceLabel + where + ".\n\nIf this was you, no action is needed. If not, change your login email’s " +
			"password and turn on two-step verification in Settings → Security.",
	})
}

type adminTokens struct{ issuer *auth.Issuer }

func (t adminTokens) MintAdmin(adminID uuid.UUID, role string, perms []string) (string, int64, error) {
	tok, exp, err := t.issuer.Mint(auth.Claims{
		UserID:   adminID,
		RoleID:   role, // the admin role travels in rid; the middleware reads it back for /me etc.
		Perms:    perms,
		Audience: auth.AudAdmin,
	})
	if err != nil {
		return "", 0, err
	}
	return tok, exp.Unix(), nil
}

// adminSender delivers the login OTP through the globally-selected email provider. Best-effort:
// a send failure is logged by the admin service; the code is still valid in Redis.
type adminSender struct {
	reg *providers.Registry
	log *slog.Logger
}

func (s adminSender) SendOTP(ctx context.Context, email, code string) error {
	em, err := s.reg.Email(ctx)
	if err != nil {
		return err
	}
	return em.SendEmail(ctx, providers.Email{
		To:      []string{email},
		Subject: "Your Servd admin sign-in code",
		Text:    "Your Servd admin console sign-in code is " + code + ". It expires in 10 minutes.",
	})
}

// adminFlags adapts the config store to the admin Flags seam (global-scope runtime flags only).
type adminFlags struct{ cfg *configstore.Store }

func (f adminFlags) GetGlobalString(ctx context.Context, key, def string) string {
	return f.cfg.GetString(ctx, key, def, nil, nil)
}

func (f adminFlags) SetGlobal(ctx context.Context, key string, value any, updatedBy *uuid.UUID) error {
	return f.cfg.Set(ctx, configstore.ScopeGlobal, nil, key, value, updatedBy)
}

// adminMoneyOps routes admin money actions through the SAME ledger-safe domain services the owner
// uses: refunds through the payment module, payout re-queue through the payout service. Admin never
// posts to the ledger directly (RFC §7d.iii).
type adminMoneyOps struct {
	payment *payment.Module
	payout  payout.Service
}

func (m adminMoneyOps) Refund(ctx context.Context, businessID, paymentID uuid.UUID, amount money.Money, reason string) error {
	// AdminRefund already carries its failing code via codes.NewError, so the admin caller can relay
	// a business-rule rejection as a 4xx (MO-F1). Pass it straight through.
	return m.payment.AdminRefund(ctx, businessID, paymentID, amount.Amount())
}

func (m adminMoneyOps) RetryPayout(ctx context.Context, businessID, payoutID uuid.UUID) error {
	// RequeuePayout carries a business-rule rejection's code via codes.NewError (MO-F1), so admin can
	// relay a 4xx; a raw infra error stays uncoded and maps to admin's generic 500. Pass it through.
	return m.payout.RequeuePayout(ctx, businessID, payoutID)
}

// newSuspensionGate builds the money-route suspension middleware (BUG-08). It reads the caller's
// business status (cached in Redis for a few seconds to keep these low-RPS routes cheap) and 403s a
// suspended tenant with SV-AUTHZ-ERR-0009. It runs AFTER the authenticator, so a principal is set.
// Fail-closed: an unresolved principal or an unreadable status blocks the money action.
func newSuspensionGate(pool *pgxpool.Pool, rdb *goredis.Client, ru *httpx.ResponseUtil, log *slog.Logger) gin.HandlerFunc {
	const cacheTTL = 5 * time.Second
	q := db.New(pool)
	return func(c *gin.Context) {
		p, ok := identity.CurrentPrincipal(c)
		if !ok {
			ru.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		ctx := c.Request.Context()
		cacheKey := "bizstatus:" + p.BusinessID.String()

		status := ""
		if rdb != nil {
			if v, err := rdb.Get(ctx, cacheKey).Result(); err == nil {
				status = v
			}
		}
		if status == "" {
			s, err := q.GetBusinessStatus(ctx, p.BusinessID)
			if err != nil {
				// Fail CLOSED on the money path — don't let a withdrawal through on a DB blip.
				log.Warn("suspension gate: status read failed (blocking)", "business", p.BusinessID.String(), "err", err.Error())
				ru.FailCode(c, codes.BusinessSuspended)
				c.Abort()
				return
			}
			status = s
			if rdb != nil {
				_ = rdb.Set(ctx, cacheKey, status, cacheTTL).Err()
			}
		}
		if status != "active" {
			ru.FailCode(c, codes.BusinessSuspended)
			c.Abort()
			return
		}
		c.Next()
	}
}

// payoutAccountCooldown reads PAYOUT_ACCOUNT_COOLDOWN (a Go duration, e.g. "24h"; "0" disables). Default 24h.
func payoutAccountCooldown() time.Duration {
	raw := strings.TrimSpace(os.Getenv("PAYOUT_ACCOUNT_COOLDOWN"))
	if raw == "" {
		return 24 * time.Hour
	}
	if raw == "0" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return 24 * time.Hour
	}
	return d
}

func getenvDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// onboardingBilling adapts the subscription service to identity.BillingSeam (sprint 021 F7 onboarding
// checkout). One-way seam: the identity module calls this interface; it never imports subscription.
type onboardingBilling struct{ sub subscription.Service }

func (b onboardingBilling) ListPlans(ctx context.Context) ([]identity.OnboardingPlan, error) {
	res := b.sub.ListPlans(ctx)
	if !res.IsOk() {
		return nil, fmt.Errorf("list plans: %s", res.Failure().Code.Identity)
	}
	out := make([]identity.OnboardingPlan, 0, len(res.Value()))
	for _, p := range res.Value() {
		prices := map[string]int64{}
		for cyc, m := range p.Prices {
			prices[cyc] = m.Amount()
		}
		limits := map[string]int{}
		for k, v := range p.Limits {
			limits[k] = int(v)
		}
		out = append(out, identity.OnboardingPlan{
			Code: p.Code, Name: p.Name, Currency: p.Currency,
			Prices: prices, Limits: limits, Features: p.Features,
		})
	}
	return out, nil
}

func (b onboardingBilling) StartSubscription(ctx context.Context, businessID uuid.UUID, planCode, cycle, email string) (string, error) {
	// The onboarding trial: chosen plan, 1-month card-up-front trial, hosted add-card URL returned. The
	// subscription service sets trial_ends_at = now + 1 month and opens the card session with a ₦100
	// verify hold (refunded once the card lands).
	url, err := b.sub.StartOnboardingTrial(ctx, businessID, planCode, cycle, email)
	if err != nil {
		// Translate the subscription module's client-input sentinels onto identity's seam sentinel, so the
		// identity module returns a 400 (BUG-04) without importing the subscription package.
		if errors.Is(err, subscription.ErrUnknownPlan) || errors.Is(err, subscription.ErrInvalidCycle) || errors.Is(err, subscription.ErrCycleNotPriced) {
			return "", fmt.Errorf("%w: %v", identity.ErrOnboardingInvalidInput, err)
		}
		if errors.Is(err, subscription.ErrBillingEmailUndeliverable) {
			return "", fmt.Errorf("%w: %v", identity.ErrOnboardingBillingEmail, err)
		}
		return "", err
	}
	return url, nil
}

func (b onboardingBilling) HasPlatformPlan(ctx context.Context, businessID uuid.UUID) (bool, error) {
	return b.sub.HasPlatformPlan(ctx, businessID)
}

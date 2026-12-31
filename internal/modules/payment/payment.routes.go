package payment

import (
	"context"
	"log/slog"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"time"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"
	"servd/backend/internal/platform/providers"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
)

// Deps are injected by the composition root. Staff payment actions need auth + collect-payments
// (refunds additionally need issue-refunds + manager step-up, enforced by the injected middleware).
// The webhook endpoints are PUBLIC + unauthenticated by design (RFC §6f.i) — a reconcile callback
// must stay reachable even if the payments feature is flagged off.
type Deps struct {
	Pool           *pgxpool.Pool
	Redis          *goredis.Client // for the Idempotency-Key middleware on money routes (BUG-04)
	RU             *httpx.ResponseUtil
	Log            *slog.Logger
	Provider       Provider
	Orders         OrderLookup
	GuestOrders    GuestOrderLookup // FLAG-23: resolves a guest's (token, ref) to an order
	Raw            RawCapture
	Scheduler      PollScheduler // poll-first backoff schedule (Redis-backed); nil = verify-only
	Principal      PrincipalFunc
	Auth           gin.HandlerFunc
	RequireCollect gin.HandlerFunc // collect-payments
	RequireRefund  gin.HandlerFunc // issue-refunds
	GuestLimiter   gin.HandlerFunc // per-IP rate limit for the public guest Pay-now route (FLAG-23)
	// RequireActive blocks a suspended business from settling/refunding even with a still-valid
	// access token minted before suspension (BUG-08). Optional — a nil gate is a no-op (tests).
	RequireActive gin.HandlerFunc
	// RefundApproval tells whether this business's refunds need a second person (plan feature + its own
	// setting). Optional: nil means refunds go straight through (tests).
	RefundApproval ApprovalPolicy
}

type Module struct {
	controller     *controller
	svc            *service
	ru             *httpx.ResponseUtil
	redis          *goredis.Client
	auth           gin.HandlerFunc
	requireCollect gin.HandlerFunc
	requireRefund  gin.HandlerFunc
	requireActive  gin.HandlerFunc
	guestLimiter   gin.HandlerFunc
	refundReqs     *refundRequests
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool), d.Provider, d.Orders, d.GuestOrders, d.Raw, d.Log)
	if d.Scheduler != nil {
		svc = svc.WithScheduler(d.Scheduler)
	}
	return &Module{
		refundReqs:     newRefundRequests(d.Pool, svc, d.RefundApproval),
		controller:     newController(svc, d.RU, d.Principal),
		svc:            svc,
		ru:             d.RU,
		redis:          d.Redis,
		auth:           d.Auth,
		requireCollect: d.RequireCollect,
		requireRefund:  d.RequireRefund,
		requireActive:  d.RequireActive,
		guestLimiter:   d.GuestLimiter,
	}
}

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// SetCardSetupHook wires the subscription module's card-setup-completion handler (sprint 016), called at
// the composition root after both modules are built (payment is constructed first).
func (m *Module) SetCardSetupHook(h func(ctx context.Context, ev providers.WebhookEvent) error) {
	m.svc.WithCardSetupHook(h)
}

// AdminRefund is the admin money-ops seam (RFC §7d.iii): it runs the SAME ledger-safe Refund path
// the staff controller uses, so an admin-issued refund posts the same balanced journal and emits
// the same events. amountMinor == 0 means a full refund. It carries the failing code across this
// plain-error seam with codes.NewError, so the admin caller can relay a business-rule rejection
// (e.g. refund-too-much → 409) as a 4xx instead of flattening every failure to a 500 (MO-F1).
func (m *Module) AdminRefund(ctx context.Context, businessID, paymentID uuid.UUID, amountMinor int64) error {
	req := RefundReq{PaymentID: paymentID.String()}
	if amountMinor > 0 {
		req.AmountMinor = &amountMinor
	}
	res := m.svc.Refund(ctx, businessID, req)
	if res.IsOk() {
		return nil
	}
	f := res.Failure()
	return codes.NewError(f.Code, f.Diagnostic)
}

// ReconcilePending is the worker's poll-first settle pass (RFC §6 poll-first): verify pending
// payments the on-demand schedule says are due, plus a backstop sweep of pending rows older than
// backstopOlderThan. Exposed so cmd/worker can tick it like the renewal/payout passes.
func (m *Module) ReconcilePending(ctx context.Context, batch int32, backstopOlderThan time.Duration) (int, error) {
	return m.svc.ReconcilePending(ctx, batch, backstopOlderThan)
}

// Register mounts the payment routes (RFC §10 staff + §6f webhooks).
func (m *Module) Register(r *gin.RouterGroup) {
	// staff payment actions — auth + collect-payments (+ suspension gate, BUG-08).
	staff := r.Group("/staff/payments")
	staff.Use(m.auth, m.requireCollect)
	if m.requireActive != nil {
		staff.Use(m.requireActive)
	}
	{
		// BUG-04: the Idempotency-Key is REQUIRED on the money-moving POSTs (API.md), mounted per
		// route with a route-scoped key so a client retry replays the first response instead of
		// re-running the handler (which also blunts the double-settle/double-refund races). GET/:id
		// stays header-free. The mw is a no-op when Redis isn't wired (reduced test wiring).
		charge, cash := m.controller.initiate, m.controller.cash
		if m.redis != nil {
			staff.POST("/charge", cosmos.Require(catalogue.PermPaymentChargeInitiate), httpx.Idempotency(m.redis, m.ru, "pay:charge", true, 24*time.Hour), charge)
			staff.POST("/cash", cosmos.Require(catalogue.PermPaymentCashRecord), httpx.Idempotency(m.redis, m.ru, "pay:cash", true, 24*time.Hour), cash)
			staff.POST("/refund", cosmos.Require(catalogue.PermPaymentRefund), httpx.Idempotency(m.redis, m.ru, "pay:refund", true, 24*time.Hour), m.requireRefund, m.refundOrRequest)
		} else {
			staff.POST("/charge", cosmos.Require(catalogue.PermPaymentChargeInitiate), charge)
			staff.POST("/cash", cosmos.Require(catalogue.PermPaymentCashRecord), cash)
			staff.POST("/refund", cosmos.Require(catalogue.PermPaymentRefund), m.requireRefund, m.refundOrRequest)
		}
		staff.GET("/:id", cosmos.Require(catalogue.PermPaymentView), m.controller.get)
		// On-demand "verify now" (poll-first): re-check a payment against the provider immediately and
		// arm the backoff poll if still pending. No Idempotency-Key — it's a safe, idempotent re-check.
		staff.POST("/:id/verify", cosmos.Require(catalogue.PermPaymentVerify), m.controller.verify)
	}
	// Payments for an order. The path segment MUST use the SAME wildcard name (`:id`) the order
	// module registers at `/staff/orders/:id/...` — gin/httprouter forbids two different param names
	// (`:id` vs `:orderId`) at the same position on one engine, and the composition root mounts both
	// modules together.
	// refund approvals (sprint 022 D22-22): a refund is requested, then approved by a different person.
	r.GET("/staff/refund-requests", m.auth, cosmos.Require(catalogue.PermPaymentRefundApprove), m.listRefundRequests)
	r.POST("/staff/refund-requests/:id/approve", m.auth, cosmos.Require(catalogue.PermPaymentRefundApprove), m.decideRefundRequest(true))
	r.POST("/staff/refund-requests/:id/reject", m.auth, cosmos.Require(catalogue.PermPaymentRefundApprove), m.decideRefundRequest(false))
	r.GET("/staff/orders/:id/payments", m.auth, cosmos.Require(catalogue.PermPaymentView), m.requireCollect, m.controller.listForOrder)

	// guest Pay-now (FLAG-23) — PUBLIC, rate-limited, no auth: the table token is the handle. MUST use
	// the SAME wildcard name (`:tableToken`) the order module registers at `/orders/:tableToken`, or
	// gin rejects two param names at one position on the shared engine. Creates a real pending charge
	// so the provider webhook has a payment to find and actually flips the order to paid.
	guestPay := []gin.HandlerFunc{cosmos.Capability("table-token")}
	if m.guestLimiter != nil {
		guestPay = append(guestPay, m.guestLimiter)
	}
	guestPay = append(guestPay, m.controller.guestInitiate)
	r.POST("/orders/:tableToken/pay", guestPay...)

	// Guest "I've paid" (poll-first, PUBLIC): verify by the payment ref the Pay-now response gave the
	// guest. Rate-limited like the other guest routes. The ref (SV-PAY-…) is the unguessable handle.
	guestVerify := []gin.HandlerFunc{cosmos.Capability("order-ref")}
	if m.guestLimiter != nil {
		guestVerify = append(guestVerify, m.guestLimiter)
	}
	guestVerify = append(guestVerify, m.controller.guestVerify)
	r.POST("/payments/ref/:ref/verify", guestVerify...)

	// webhooks — PUBLIC, unauthenticated, raw-body; signature is the auth (RFC §6f.i)
	r.POST("/webhooks/payshiga", cosmos.Public(), m.controller.webhook("payshiga"))
	r.POST("/webhooks/paystack", cosmos.Public(), m.controller.webhook("paystack"))
	r.POST("/webhooks/bachs", cosmos.Public(), m.controller.webhook("bachs")) // Bachs X-Bachs-Signature-V2 nudge
	r.POST("/webhooks/mock", cosmos.Public(), m.controller.webhook("mock"))   // the mock provider's delayed webhook
}

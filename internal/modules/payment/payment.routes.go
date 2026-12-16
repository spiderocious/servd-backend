package payment

import (
	"context"
	"errors"
	"log/slog"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root. Staff payment actions need auth + collect-payments
// (refunds additionally need issue-refunds + manager step-up, enforced by the injected middleware).
// The webhook endpoints are PUBLIC + unauthenticated by design (RFC §6f.i) — a reconcile callback
// must stay reachable even if the payments feature is flagged off.
type Deps struct {
	Pool           *pgxpool.Pool
	RU             *httpx.ResponseUtil
	Log            *slog.Logger
	Provider       Provider
	Orders         OrderLookup
	Raw            RawCapture
	Principal      PrincipalFunc
	Auth           gin.HandlerFunc
	RequireCollect gin.HandlerFunc // collect-payments
	RequireRefund  gin.HandlerFunc // issue-refunds
}

type Module struct {
	controller     *controller
	svc            *service
	auth           gin.HandlerFunc
	requireCollect gin.HandlerFunc
	requireRefund  gin.HandlerFunc
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool), d.Provider, d.Orders, d.Raw, d.Log)
	return &Module{
		controller:     newController(svc, d.RU, d.Principal),
		svc:            svc,
		auth:           d.Auth,
		requireCollect: d.RequireCollect,
		requireRefund:  d.RequireRefund,
	}
}

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// AdminRefund is the admin money-ops seam (RFC §7d.iii): it runs the SAME ledger-safe Refund path
// the staff controller uses, so an admin-issued refund posts the same balanced journal and emits
// the same events. amountMinor == 0 means a full refund. Returns a plain error (code identity +
// diagnostic) because the caller is the admin module, not an HTTP controller.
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
	msg := f.Code.Identity
	if f.Diagnostic != "" {
		msg += ": " + f.Diagnostic
	}
	return errors.New(msg)
}

// Register mounts the payment routes (RFC §10 staff + §6f webhooks).
func (m *Module) Register(r *gin.RouterGroup) {
	// staff payment actions — auth + collect-payments
	staff := r.Group("/staff/payments")
	staff.Use(m.auth, m.requireCollect)
	{
		staff.POST("/charge", m.controller.initiate)
		staff.POST("/cash", m.controller.cash)
		staff.GET("/:id", m.controller.get)
		staff.POST("/refund", m.requireRefund, m.controller.refund) // extra issue-refunds gate
	}
	// Payments for an order. The path segment MUST use the SAME wildcard name (`:id`) the order
	// module registers at `/staff/orders/:id/...` — gin/httprouter forbids two different param names
	// (`:id` vs `:orderId`) at the same position on one engine, and the composition root mounts both
	// modules together.
	r.GET("/staff/orders/:id/payments", m.auth, m.requireCollect, m.controller.listForOrder)

	// webhooks — PUBLIC, unauthenticated, raw-body; signature is the auth (RFC §6f.i)
	r.POST("/webhooks/payshiga", m.controller.webhook("payshiga"))
	r.POST("/webhooks/paystack", m.controller.webhook("paystack"))
	r.POST("/webhooks/mock", m.controller.webhook("mock")) // the mock provider's delayed webhook
}

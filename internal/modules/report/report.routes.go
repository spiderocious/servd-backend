package report

import (
	"context"
	"log/slog"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root. Reports are owner + view-reports gated.
type Deps struct {
	Pool               *pgxpool.Pool
	RU                 *httpx.ResponseUtil
	Log                *slog.Logger
	Currency           string
	Principal          PrincipalFunc
	Auth               gin.HandlerFunc
	RequireViewReports gin.HandlerFunc
}

type Module struct {
	controller         *controller
	auth               gin.HandlerFunc
	requireViewReports gin.HandlerFunc
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool), d.Currency)
	return &Module{
		controller:         newController(svc, d.RU, d.Principal),
		auth:               d.Auth,
		requireViewReports: d.RequireViewReports,
	}
}

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// Register mounts the owner reports routes (RFC §10i).
func (m *Module) Register(r *gin.RouterGroup) {
	g := r.Group("/owner/reports")
	g.Use(m.auth, m.requireViewReports)
	{
		g.GET("/summary", m.controller.summary)
		g.GET("/summary/compare", m.controller.summaryCompare) // FLAG-21: period-over-period deltas
		g.GET("/sales", m.controller.sales)
		g.GET("/sales/items", m.controller.salesItems)              // FLAG-21: per-item breakdown (?top=N)
		g.GET("/sales/items/export", m.controller.salesItemsExport) // #20: CSV export of the per-item sales
		g.GET("/payments", m.controller.payments)
		g.GET("/payments/items", m.controller.paymentItems)              // #18: itemized per-payment history
		g.GET("/payments/items/export", m.controller.paymentItemsExport) // #20: CSV export of the payments history
		g.GET("/waiter-calls", m.controller.waiterCalls)
		g.GET("/waiter-calls/breakdown", m.controller.waiterCallsBreakdown) // FLAG-21: by waiter + reason
		g.GET("/prep-time", m.controller.prepTime)                          // honest average kitchen prep time
	}
}

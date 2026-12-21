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

	// PDF export (sprint-013, note-01 #11). All optional: when ExportQueue is nil the export endpoints
	// return "unavailable" rather than 500, so a deploy without the queue degrades cleanly.
	ExportQueue   ExportEnqueuer         // the Redis export work queue (request-time enqueue)
	ExportStorage providers.BlobStorage  // R2/mock (worker-time PutObject + PresignDownload)
	ExportMailer  ExportMailer           // the "ready" email sender (optional)
	UserEmail     userLookup             // resolve a requester's email for the ready email (optional)
	BusinessName  func(context.Context, uuid.UUID) (string, bool) // PDF header name (optional)
	OwnerBaseURL  string                 // owner app base, for a human link in the email
}

type Module struct {
	controller         *controller
	svc                *service
	auth               gin.HandlerFunc
	requireViewReports gin.HandlerFunc
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool), d.Currency)
	svc.WithExport(
		NewExportRepo(d.Pool),
		exportDeps{
			queue:   d.ExportQueue,
			storage: d.ExportStorage,
			mailer:  d.ExportMailer,
			lookup:  d.UserEmail,
			baseURL: d.OwnerBaseURL,
			now:     time.Now,
		},
		d.BusinessName,
	)
	m := &Module{
		controller:         newController(svc, d.RU, d.Principal),
		auth:               d.Auth,
		requireViewReports: d.RequireViewReports,
		svc:                svc,
	}
	return m
}

// WorkerService is the worker-facing surface: the export consumer in cmd/worker pops the queue and
// calls RunExport. Exposed so the composition root can hand the worker a running export service.
type WorkerService interface {
	RunExport(ctx context.Context, job ExportJob) error
}

// Worker returns the module's export worker service (for cmd/worker to drive).
func (m *Module) Worker() WorkerService { return m.svc }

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

		// PDF export (sprint-013, note-01 #11): POST to enqueue, GET to poll/list.
		g.POST("/summary/export", m.controller.requestExport("summary"))
		g.POST("/sales/items/export/pdf", m.controller.requestExport("item_sales"))
		g.POST("/payments/items/export/pdf", m.controller.requestExport("payments"))
		g.POST("/waiter-calls/export", m.controller.requestExport("waiter_calls"))
		g.POST("/prep-time/export", m.controller.requestExport("prep_time"))
		g.GET("/exports", m.controller.listExports)
		g.GET("/exports/:id", m.controller.getExport)
	}
}

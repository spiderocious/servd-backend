package report

import (
	"context"
	"log/slog"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"

	"servd/backend/internal/platform/exportjob"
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

	// Export is the shared async-export engine (internal/platform/exportjob). The report module
	// registers itself as the "report" producer on it (see RegisterRenderer, called by the composition
	// root) and the controller drives it for the POST-export / GET-poll endpoints. Optional: when nil
	// the export endpoints return "unavailable" rather than 500, so a deploy without the engine (or its
	// queue) degrades cleanly. The CSV export endpoints do not use it.
	Export *exportjob.Service
}

type Module struct {
	controller         *controller
	svc                *service
	auth               gin.HandlerFunc
	requireViewReports gin.HandlerFunc
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool), d.Currency)
	return &Module{
		controller:         newController(svc, d.Export, d.RU, d.Principal),
		auth:               d.Auth,
		requireViewReports: d.RequireViewReports,
		svc:                svc,
	}
}

// Renderer returns the report module's export renderer so the composition root can register it on the
// shared export engine: engine.Register(report.ProducerKey, reportMod.Renderer()).
func (m *Module) Renderer() exportjob.Renderer { return NewRenderer(m.svc) }

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// Register mounts the owner reports routes (RFC §10i).
func (m *Module) Register(r *gin.RouterGroup) {
	g := r.Group("/owner/reports")
	g.Use(m.auth, m.requireViewReports, m.controller.validRange)
	{
		g.GET("/summary", cosmos.Require(catalogue.PermReportSummaryView), m.controller.summary)
		g.GET("/summary/compare", cosmos.Require(catalogue.PermReportSummaryView), m.controller.summaryCompare) // FLAG-21: period-over-period deltas
		g.GET("/sales", cosmos.Require(catalogue.PermReportSalesView), m.controller.sales)
		g.GET("/sales/items", cosmos.Require(catalogue.PermReportSalesView), m.controller.salesItems)              // FLAG-21: per-item breakdown (?top=N)
		g.GET("/sales/items/export", cosmos.Require(catalogue.PermReportExportCsv), m.controller.salesItemsExport) // #20: CSV export of the per-item sales
		g.GET("/payments", cosmos.Require(catalogue.PermReportPaymentsView), m.controller.payments)
		g.GET("/payments/items", cosmos.RequireAny(catalogue.PermReportOrdersView, catalogue.PermReportPaymentsView), m.controller.paymentItems) // #18: itemized per-payment history
		g.GET("/payments/items/export", cosmos.Require(catalogue.PermReportExportCsv), m.controller.paymentItemsExport)                          // #20: CSV export of the payments history
		g.GET("/waiter-calls", cosmos.Require(catalogue.PermReportWaiterCallsView), m.controller.waiterCalls)
		g.GET("/waiter-calls/breakdown", cosmos.Require(catalogue.PermReportWaiterCallsView), m.controller.waiterCallsBreakdown) // FLAG-21: by waiter + reason
		g.GET("/prep-time", cosmos.Require(catalogue.PermReportPrepTimeView), m.controller.prepTime)                             // honest average kitchen prep time

		// PDF export (sprint-013, note-01 #11) via the shared export engine: POST to enqueue, GET to
		// poll/list. Each POST names the report kind; the controller maps it to the "report" producer.
		g.POST("/summary/export", cosmos.RequireAny(catalogue.PermReportExportCsv, catalogue.PermReportExportPdf), m.controller.requestExport("summary"))
		g.POST("/sales/items/export/pdf", cosmos.RequireAny(catalogue.PermReportExportCsv, catalogue.PermReportExportPdf), m.controller.requestExport("item_sales"))
		g.POST("/payments/items/export/pdf", cosmos.RequireAny(catalogue.PermReportExportCsv, catalogue.PermReportExportPdf), m.controller.requestExport("payments"))
		g.POST("/waiter-calls/export", cosmos.RequireAny(catalogue.PermReportExportCsv, catalogue.PermReportExportPdf), m.controller.requestExport("waiter_calls"))
		g.POST("/prep-time/export", cosmos.RequireAny(catalogue.PermReportExportCsv, catalogue.PermReportExportPdf), m.controller.requestExport("prep_time"))
		g.GET("/exports", cosmos.Require(catalogue.PermReportExportsManage), m.controller.listExports)
		g.GET("/exports/:id", cosmos.Require(catalogue.PermReportExportsManage), m.controller.getExport)
		g.POST("/exports/:id/cancel", cosmos.Require(catalogue.PermReportExportsManage), m.controller.cancelExport)
	}
}

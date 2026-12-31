package subscription

import (
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"context"
	"log/slog"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root. Billing is OWNER-ONLY (RFC §3f — billing screens live
// under /owner); the plan catalogue is public so the marketing/pricing page can read it pre-signup.
type Deps struct {
	Pool         *pgxpool.Pool
	RU           *httpx.ResponseUtil
	Log          *slog.Logger
	Provider     Provider
	Principal    PrincipalFunc
	Auth         gin.HandlerFunc
	RequireOwner gin.HandlerFunc
	// Storage resolves the active object store for rendering/serving invoice PDFs (global registry
	// selection). nil ⇒ invoice downloads return a clean "temporarily unavailable".
	Storage StorageResolver
}

type Module struct {
	controller   *controller
	Service      Service // exported: the feature-gate + signup hook + worker renewal seam
	svc          *service
	auth         gin.HandlerFunc
	requireOwner gin.HandlerFunc
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool), d.Provider, d.Log)
	if d.Storage != nil {
		svc.WithStorage(d.Storage)
	}
	return &Module{
		controller:   newController(svc, d.RU, d.Principal),
		Service:      svc,
		svc:          svc,
		auth:         d.Auth,
		requireOwner: d.RequireOwner,
	}
}

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// Register mounts the subscription routes (RFC §10 owner billing + public plans).
func (m *Module) Register(r *gin.RouterGroup) {
	// public plan catalogue (pricing page) — no auth, no business scope.
	r.GET("/plans", cosmos.Public(), m.controller.plans)

	// owner billing — auth + owner audience.
	bill := r.Group("/owner/billing")
	bill.Use(m.auth, m.requireOwner)
	{
		bill.GET("", cosmos.Require(catalogue.PermBillingView), m.controller.billing)
		bill.POST("/plan", cosmos.Require(catalogue.PermBillingPlanChange), m.controller.changePlan)
		bill.PATCH("/contact", cosmos.Require(catalogue.PermBillingContactEdit), m.controller.setBillingContact) // #12 billing contact email
		bill.POST("/card/initiate", cosmos.Require(catalogue.PermBillingCardAdd), m.controller.initiateCardSetup) // FLAG-02: hosted add-card session
		bill.POST("/card", cosmos.Require(catalogue.PermBillingCardAdd), m.controller.setCard)
		bill.POST("/subscriptions", cosmos.RequireAny(catalogue.PermBillingCardAdd, catalogue.PermBillingPlanChange), m.controller.startSubscription) // sprint 016: general Start(purpose)
		bill.POST("/cancel", cosmos.Require(catalogue.PermBillingSubscriptionCancel), m.controller.cancel)
		bill.POST("/pause", cosmos.Require(catalogue.PermBillingSubscriptionPause), m.controller.pause)
		bill.POST("/resume", cosmos.Require(catalogue.PermBillingSubscriptionResume), m.controller.resume)
		bill.GET("/invoices", cosmos.Require(catalogue.PermBillingInvoicesList), m.controller.listInvoices)
		bill.GET("/invoices/:id", cosmos.Require(catalogue.PermBillingInvoicesList), m.controller.getInvoice)
		bill.GET("/invoices/:id/pdf", cosmos.Require(catalogue.PermBillingInvoicesPdf), m.controller.invoicePDF) // note-01 #11: real downloadable invoice PDF

	}
}

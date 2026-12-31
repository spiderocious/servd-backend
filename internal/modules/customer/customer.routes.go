package customer

import (
	"context"
	"log/slog"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root. The Customers section is owner-facing and gated by
// manage-tables (the same permission that controls "Ask for guest details" on a table, so whoever can
// turn collection on can see the collected customers).
type Deps struct {
	Pool                *pgxpool.Pool
	RU                  *httpx.ResponseUtil
	Log                 *slog.Logger
	Principal           PrincipalFunc
	Auth                gin.HandlerFunc
	RequireManageTables gin.HandlerFunc
}

type Module struct {
	controller          *controller
	Service             controllerService
	auth                gin.HandlerFunc
	requireManageTables gin.HandlerFunc
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool))
	return &Module{
		controller:          newController(svc, d.RU, d.Principal),
		Service:             svc,
		auth:                d.Auth,
		requireManageTables: d.RequireManageTables,
	}
}

func (m *Module) Init(ctx context.Context) error {
	registerMessages()
	return messages.MustHave(requiredMessageKeys()...)
}

// Register mounts the owner Customers routes (sprint 019 F3).
func (m *Module) Register(r *gin.RouterGroup) {
	owner := r.Group("/owner/customers")
	owner.Use(m.auth, m.requireManageTables)
	{
		owner.GET("", cosmos.Require(catalogue.PermCustomerList), m.controller.list)
		owner.GET("/:phone", cosmos.Require(catalogue.PermCustomerView), m.controller.detail)
		owner.GET("/:phone/orders", cosmos.Require(catalogue.PermCustomerOrdersView), m.controller.orders)
		owner.GET("/:phone/usual", cosmos.Require(catalogue.PermCustomerUsualView), m.controller.usual)
		owner.GET("/:phone/notes", cosmos.Require(catalogue.PermCustomerNotesView), m.controller.notes)
		owner.GET("/:phone/staff-notes", cosmos.Require(catalogue.PermCustomerNotesView), m.controller.staffNotes)
		owner.POST("/:phone/staff-notes", cosmos.Require(catalogue.PermCustomerNotesView), m.controller.addStaffNote)
		owner.DELETE("/:phone", cosmos.Require(catalogue.PermCustomerDelete), m.controller.del)
	}
}

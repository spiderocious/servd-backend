package call

import (
	"context"
	"log/slog"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root. Guest calls are public (token in path, rate-limited);
// the waiter board + actions need auth + the table-calls permission. The kitchen "order is late"
// call reuses the same create path with source=kitchen and no throttle.
type Deps struct {
	Pool              *pgxpool.Pool
	RU                *httpx.ResponseUtil
	Log               *slog.Logger
	Tokens            TokenResolver
	Principal         PrincipalFunc
	Auth              gin.HandlerFunc
	RequireTableCalls gin.HandlerFunc // table-calls
	GuestLimiter      gin.HandlerFunc
}

type Module struct {
	controller        *controller
	svc               *service
	auth              gin.HandlerFunc
	requireTableCalls gin.HandlerFunc
	guestLimiter      gin.HandlerFunc
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool), d.Tokens, d.Log)
	return &Module{
		controller:        newController(svc, d.RU, d.Principal),
		svc:               svc,
		auth:              d.Auth,
		requireTableCalls: d.RequireTableCalls,
		guestLimiter:      d.GuestLimiter,
	}
}

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// Register mounts the call routes (RFC §10 guest + §10e waiter).
func (m *Module) Register(r *gin.RouterGroup) {
	// guest — public, rate-limited
	guest := r.Group("/calls")
	if m.guestLimiter != nil {
		guest.Use(m.guestLimiter)
	}
	guest.POST("/:tableToken", cosmos.Capability("table-token"), m.controller.createGuest)
	guest.GET("/track/:id", cosmos.Capability("call-id"), m.controller.trackGuest)
	guest.POST("/track/:id/cancel", cosmos.Capability("call-id"), m.controller.cancelGuest)

	// staff waiter board — auth + table-calls
	staff := r.Group("/staff/calls")
	staff.Use(m.auth, m.requireTableCalls)
	{
		staff.GET("/:id", cosmos.Require(catalogue.PermCallView), m.controller.get)
		staff.POST("/:id/accept", cosmos.Require(catalogue.PermCallAccept), m.controller.accept)
		staff.POST("/:id/pass", cosmos.Require(catalogue.PermCallPass), m.controller.pass)
		staff.POST("/:id/done", cosmos.Require(catalogue.PermCallDone), m.controller.done)
		staff.POST("/:id/cancel", cosmos.Require(catalogue.PermCallCancel), m.controller.cancel)
	}
	// per-branch list
	r.GET("/staff/branches/:branchId/calls", m.auth, cosmos.Require(catalogue.PermCallList), m.requireTableCalls, m.controller.list)

	// kitchen "order is late" call
	r.POST("/staff/kitchen/call-waiter", m.auth, cosmos.Require(catalogue.PermKitchenCallWaiter), m.requireTableCalls, m.kitchenCall)

	// staff "call for help" — a waiter/staffer raising a hand to the floor (source=staff). Same board
	// and lifecycle as every other call; table/area optional.
	// The branch comes from the path (staff tokens carry no branch claim), like the per-branch list.
	r.POST("/staff/branches/:branchId/calls/help", m.auth, cosmos.Require(catalogue.PermCallHelp), m.requireTableCalls, m.staffHelp)
}

// kitchenCallReq is the body for the kitchen "order is late" call — the kitchen client already has
// the table/area/order from the ticket it's looking at.
type kitchenCallReq struct {
	TableID       *string `json:"tableId"`
	AreaID        *string `json:"areaId"`
	LinkedOrderID *string `json:"linkedOrderId"`
	Note          *string `json:"note"`
}

func (m *Module) kitchenCall(c *gin.Context) {
	biz, _, ok := m.controller.principals(c)
	if !ok {
		return
	}
	bizS, branchS, _, _ := m.controller.principal(c)
	_ = bizS
	branchID, err := uuid.Parse(branchS)
	if err != nil {
		m.controller.ru.FailCode(c, codes.ReqValidation)
		return
	}
	var req kitchenCallReq
	_ = c.ShouldBindJSON(&req)
	httpx.Result(m.controller.ru, c, m.svc.CreateKitchenCall(
		c.Request.Context(), biz, branchID,
		parseOpt(req.TableID), parseOpt(req.AreaID), parseOpt(req.LinkedOrderID), req.Note,
	))
}

// staffHelpReq is the body for a staff "call for help" — table/area optional (a waiter asking for a
// hand may not be tied to a specific table), plus an optional note.
type staffHelpReq struct {
	TableID *string `json:"tableId"`
	AreaID  *string `json:"areaId"`
	Note    *string `json:"note"`
}

func (m *Module) staffHelp(c *gin.Context) {
	biz, _, ok := m.controller.principals(c)
	if !ok {
		return
	}
	branchID, ok := m.controller.idParam(c, "branchId")
	if !ok {
		return
	}
	var req staffHelpReq
	_ = c.ShouldBindJSON(&req)
	httpx.Result(m.controller.ru, c, m.svc.CreateStaffCall(
		c.Request.Context(), biz, branchID, parseOpt(req.TableID), parseOpt(req.AreaID), req.Note,
	))
}

func parseOpt(s *string) *uuid.UUID {
	if s == nil || *s == "" {
		return nil
	}
	id, err := uuid.Parse(*s)
	if err != nil {
		return nil
	}
	return &id
}

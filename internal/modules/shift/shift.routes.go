package shift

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

// Deps are injected by the composition root. Owner schedule CRUD needs manage-staff; the waiter
// "Me" surface needs only auth (any signed-in staff manages their own shift).
type Deps struct {
	Pool               *pgxpool.Pool
	RU                 *httpx.ResponseUtil
	Log                *slog.Logger
	Principal          PrincipalFunc
	Auth               gin.HandlerFunc
	RequireManageStaff gin.HandlerFunc // manage-staff
}

type Module struct {
	controller         *controller
	auth               gin.HandlerFunc
	requireManageStaff gin.HandlerFunc
}

func New(d Deps) *Module {
	svc := NewService(NewRepo(d.Pool), d.Log)
	return &Module{
		controller:         newController(svc, d.RU, d.Principal),
		auth:               d.Auth,
		requireManageStaff: d.RequireManageStaff,
	}
}

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// Register mounts the shift routes (RFC §10e waiter Me + owner schedule).
func (m *Module) Register(r *gin.RouterGroup) {
	// waiter "Me" — any signed-in staff manages their own shift
	me := r.Group("/staff/shift")
	me.Use(m.auth)
	{
		me.GET("", cosmos.Require(catalogue.PermShiftMeView), m.controller.me)
		me.POST("/start", cosmos.Require(catalogue.PermShiftStart), m.controller.start)
		me.POST("/break", cosmos.Require(catalogue.PermShiftBreak), m.controller.breakShift)
		me.POST("/resume", cosmos.Require(catalogue.PermShiftResume), m.controller.resume)
		me.POST("/end", cosmos.Require(catalogue.PermShiftEnd), m.controller.end)
	}

	// GAP 10: the colleague roster for a branch — who else is on shift right now — for the break-cover
	// and end-of-shift hand-off pickers. Any signed-in staff may read it (same as their own Me shift).
	r.GET("/staff/branches/:branchId/roster", cosmos.Require(catalogue.PermShiftRosterView), m.auth, m.controller.roster)

	// owner schedule — auth + manage-staff
	sched := r.Group("/owner/schedule")
	sched.Use(m.auth, m.requireManageStaff)
	{
		sched.POST("", cosmos.Require(catalogue.PermTeamScheduleCreate), m.controller.schedule)
		sched.PATCH("/:id", cosmos.Require(catalogue.PermTeamScheduleUpdate), m.controller.updateSchedule)
		sched.DELETE("/:id", cosmos.Require(catalogue.PermTeamScheduleDelete), m.controller.deleteSchedule)
	}
	r.GET("/owner/branches/:branchId/schedule", cosmos.Require(catalogue.PermTeamScheduleList), m.auth, m.requireManageStaff, m.controller.listSchedule)
}

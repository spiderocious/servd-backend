package support

import (
	"context"
	"log/slog"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepo struct{ q *db.Queries }

func (r pgRepo) Create(ctx context.Context, p db.CreateSupportRequestParams) (db.SupportRequest, error) {
	return r.q.CreateSupportRequest(ctx, p)
}

// Deps are injected by the composition root.
type Deps struct {
	Pool *pgxpool.Pool
	RU   *httpx.ResponseUtil
	Log  *slog.Logger
}

// Module is the assembled support feature.
type Module struct {
	svc Service
	ru  *httpx.ResponseUtil
}

func New(d Deps) *Module { return &Module{svc: NewService(pgRepo{q: db.New(d.Pool)}, d.Log), ru: d.RU} }

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// Register mounts POST /support/requests — public (the 404/error pages are reachable signed out) and
// guarded by the caller-supplied per-IP rate limiter.
func (m *Module) Register(r *gin.RouterGroup, mw ...gin.HandlerFunc) {
	h := append(append([]gin.HandlerFunc{}, mw...), m.create)
	r.POST("/support/requests", h...)
}

func (m *Module) create(c *gin.Context) {
	var in CreateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		m.ru.Fail(c, httpx.NewFailure(codes.ReqMalformed).WithDiagnostic(err.Error()))
		return
	}
	httpx.Result(m.ru, c, m.svc.Create(c.Request.Context(), in))
}

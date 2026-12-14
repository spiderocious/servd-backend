package lead

import (
	"context"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/mongo"
)

// Deps are what the module needs to wire itself (RFC §9e: composition root passes these in).
type Deps struct {
	DB *mongo.Database
	RU *httpx.ResponseUtil
}

// Module is the assembled lead feature: repo → service → controller. Built once at startup.
type Module struct {
	Service    Service
	controller *controller
	repo       Repository
}

// New assembles the module from its dependencies (constructor injection).
func New(d Deps) *Module {
	repo := NewMongoRepo(d.DB.Collection(collectionName))
	svc := NewService(repo)
	return &Module{
		Service:    svc,
		controller: newController(svc, d.RU),
		repo:       repo,
	}
}

// Init runs one-time, non-destructive setup: assert required message keys exist, and ensure
// indexes. Called at boot before serving. Index creation is idempotent and additive.
func (m *Module) Init(ctx context.Context) error {
	if err := messages.MustHave(requiredMessageKeys()...); err != nil {
		return err
	}
	return m.repo.EnsureIndexes(ctx)
}

// Register mounts the module's routes under the given router group. It owns its own route
// order (specific-before-param, RFC §2d.iv) — trivial here with a single route.
func (m *Module) Register(r *gin.RouterGroup) {
	r.POST("/leads", m.controller.create)
}

package aisnap

import (
	"context"
	"log/slog"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"go.mongodb.org/mongo-driver/mongo"

	"github.com/gin-gonic/gin"
)

// Deps are injected by the composition root. AI-Snap is owner + edit-menus gated at the route, and
// additionally plan-gated (RequireFeature(ai_snap)) inside the service on every action.
type Deps struct {
	Col         *mongo.Collection
	RU          *httpx.ResponseUtil
	Log         *slog.Logger
	Currency    string
	AI          AIExtractor // the platform AIService (validation + retry live there)
	Queue       Enqueuer    // the extraction work queue (async pivot, RFC-002 §3e)
	Gate        FeatureGate
	Publisher   MenuPublisher
	Outbox      Outbox
	Principal   PrincipalFunc
	Auth        gin.HandlerFunc
	RequireEdit gin.HandlerFunc // edit-menus
}

type Module struct {
	controller  *controller
	repo        Repository
	auth        gin.HandlerFunc
	requireEdit gin.HandlerFunc
}

func New(d Deps) *Module {
	repo := NewMongoRepo(d.Col)
	svc := NewService(repo, d.AI, d.Queue, d.Gate, d.Publisher, d.Outbox, d.Currency, d.Log)
	return &Module{
		controller:  newController(svc, d.RU, d.Principal),
		repo:        repo,
		auth:        d.Auth,
		requireEdit: d.RequireEdit,
	}
}

// Init asserts message keys and ensures the Mongo indexes exist (additive, safe every boot).
func (m *Module) Init(ctx context.Context) error {
	if err := messages.MustHave(requiredMessageKeys()...); err != nil {
		return err
	}
	return m.repo.EnsureIndexes(ctx)
}

// Register mounts the AI-Snap routes (RFC §10g).
func (m *Module) Register(r *gin.RouterGroup) {
	g := r.Group("/owner/aisnap/jobs")
	g.Use(m.auth, m.requireEdit)
	{
		g.POST("", m.controller.create)
		g.GET("", m.controller.list)
		g.GET("/:id", m.controller.get)
		g.POST("/:id/publish", m.controller.publish)
	}
}

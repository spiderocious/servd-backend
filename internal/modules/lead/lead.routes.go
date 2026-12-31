package lead

import (
	"servd/backend/internal/cosmos"
	"context"
	"log/slog"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/mongo"
)

// Deps are what the module needs to wire itself (RFC §9e: composition root passes these in).
type Deps struct {
	DB *mongo.Database
	RU *httpx.ResponseUtil
	// Notifier sends booking emails. Optional — nil means no email is sent, and the booking
	// behaviour is unchanged. Injected as an interface so the module never names a provider.
	Notifier BookingNotifier
	// Log is the module logger, passed to the detached email-send path. Optional.
	Log *slog.Logger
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
	opts := []ServiceOption{WithLogger(d.Log)}
	if d.Notifier != nil {
		opts = append(opts, WithNotifier(d.Notifier))
	}
	svc := NewService(repo, opts...)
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

// Register mounts the module's routes. The OPTIONS preflight is handled globally by the CORS
// middleware (RFC §2a / spec §CORS), so only POST is declared here. Route-specific middleware
// (e.g. the rate limiter for this public endpoint) is passed in by the composition root and
// applied only to this route — the RFC's per-route policy, not a blanket chain (§2d.v).
func (m *Module) Register(r *gin.RouterGroup, mw ...gin.HandlerFunc) {
	create := append(append([]gin.HandlerFunc{cosmos.Public()}, mw...), m.controller.create)
	r.POST("/demo-requests", create...)

	// Dynamic availability for the calendar: GET is public and read-only, behind the same
	// per-IP limiter as the POST so it can't be hammered. Returns the still-open slots for a date.
	avail := append(append([]gin.HandlerFunc{cosmos.Public()}, mw...), m.controller.availability)
	r.GET("/demo-requests/availability", avail...)
}

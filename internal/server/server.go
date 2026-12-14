// Package server is the composition root for the api process role (RFC §9e): it builds the
// Gin engine, applies the deliberate middleware chain, mounts the platform routes (/healthz),
// the versioned API group (/api/v1), and each module's routes. This is the ONLY place concrete
// types meet; everything else depends on interfaces.
package server

import (
	"context"
	"log/slog"
	"net/http"

	"servd/backend/internal/modules/lead"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/config"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/mongo"
	"servd/backend/internal/platform/redis"

	"github.com/gin-gonic/gin"
)

// Server bundles the configured engine and the resources it owns.
type Server struct {
	Engine *gin.Engine
	cfg    config.Config
	mongo  *mongo.Client
	redis  *redis.Client
	log    *slog.Logger
}

// New builds the server: connects nothing itself except wiring (Mongo + Redis are passed in,
// already connected), registers middleware + routes, and runs each module's one-time Init.
func New(ctx context.Context, cfg config.Config, mc *mongo.Client, rc *redis.Client, log *slog.Logger) (*Server, error) {
	if cfg.IsProd() {
		gin.SetMode(gin.ReleaseMode)
	}
	ru := httpx.NewResponseUtil(cfg.Locale)

	engine := gin.New()
	// Deliberate chain (RFC §2a), trimmed for this slice:
	engine.Use(httpx.RequestID())
	engine.Use(httpx.AccessLog(log))
	engine.Use(httpx.Recovery(ru, log))
	engine.Use(httpx.CORS(cfg.AllowOrigins))

	s := &Server{Engine: engine, cfg: cfg, mongo: mc, redis: rc, log: log}

	// --- platform routes ---
	engine.GET("/healthz", s.healthz)
	engine.NoRoute(func(c *gin.Context) { ru.FailCode(c, codes.NotFound) })

	// --- rate limiter for the public endpoint (per-IP fixed window, fail-open) ---
	demoLimiter := httpx.NewRateLimiter(rc.Raw(), httpx.RateLimitConfig{
		Max:    cfg.RateLimitMax,
		Window: cfg.RateLimitWindow,
		Prefix: "rl:demo",
	}, ru, log)

	// --- modules under /api/v1 ---
	v1 := engine.Group("/api/v1")

	leadMod := lead.New(lead.Deps{DB: mc.DB(), RU: ru})
	if err := leadMod.Init(ctx); err != nil {
		return nil, err
	}
	leadMod.Register(v1, demoLimiter.Middleware())

	return s, nil
}

// healthz is the Brimble health probe (RFC §11b.iii): cheap, pings Mongo + Redis so a dead
// dependency shows up. Mongo unreachable is degraded (503); Redis unreachable is reported but
// does NOT fail health, because rate limiting fails open — the service still books demos.
func (s *Server) healthz(c *gin.Context) {
	status := http.StatusOK
	mongoState := "ok"
	if err := s.mongo.Ping(c.Request.Context()); err != nil {
		status = http.StatusServiceUnavailable
		mongoState = "unreachable"
	}
	redisState := "ok"
	if err := s.redis.Ping(c.Request.Context()); err != nil {
		redisState = "unreachable" // noted, but not fatal (fail-open limiter)
	}
	c.JSON(status, gin.H{
		"status": map[bool]string{true: "ok", false: "degraded"}[status == http.StatusOK],
		"mongo":  mongoState,
		"redis":  redisState,
	})
}

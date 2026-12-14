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
	"servd/backend/internal/platform/mail"
	"servd/backend/internal/platform/mongo"
	"servd/backend/internal/platform/notify"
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
	// Email images: the booking emails' <img> tags load these over HTTPS (Gmail won't render
	// data: URIs). Served from the embedded mail assets so there's no separate asset deploy.
	// Point MAIL_ASSET_BASE at <this host>/email. Immutable PNGs → long cache.
	emailAssets := http.FileServer(http.FS(mail.Assets()))
	engine.GET("/email/*filepath", func(c *gin.Context) {
		c.Request.URL.Path = c.Param("filepath")
		c.Header("Cache-Control", "public, max-age=31536000, immutable")
		emailAssets.ServeHTTP(c.Writer, c.Request)
	})
	engine.NoRoute(func(c *gin.Context) { ru.FailCode(c, codes.NotFound) })

	// --- rate limiter for the public endpoint (per-IP fixed window, fail-open) ---
	demoLimiter := httpx.NewRateLimiter(rc.Raw(), httpx.RateLimitConfig{
		Max:    cfg.RateLimitMax,
		Window: cfg.RateLimitWindow,
		Prefix: "rl:demo",
	}, ru, log)

	// --- mail notifier (pluggable provider; noop when no key, so bookings never depend on it) ---
	notifier := buildNotifier(cfg, log)

	// --- modules under /api/v1 ---
	v1 := engine.Group("/api/v1")

	leadMod := lead.New(lead.Deps{DB: mc.DB(), RU: ru, Notifier: notifier, Log: log})
	if err := leadMod.Init(ctx); err != nil {
		return nil, err
	}
	leadMod.Register(v1, demoLimiter.Middleware())

	return s, nil
}

// buildNotifier selects the email provider from config. Resend when a key is present; otherwise
// a noop sender that only logs — so a missing mail key degrades gracefully and never blocks boot
// or a booking. Swapping providers later is a change HERE and nowhere else.
func buildNotifier(cfg config.Config, log *slog.Logger) lead.BookingNotifier {
	mc := cfg.Mail
	var sender notify.Sender
	if mc.Enabled() {
		sender = notify.NewResend(mc.ResendAPIKey)
		log.Info("mail provider: resend", "from", mc.From, "team", mc.TeamRecipients)
	} else {
		sender = notify.NewNoop(log)
		log.Warn("mail provider: noop (no RESEND_API_KEY) — booking emails will be logged, not sent")
	}
	return notify.New(sender, notify.Config{
		From:           mc.From,
		TeamRecipients: mc.TeamRecipients,
		ReplyTo:        mc.ReplyTo,
		AssetBase:      mc.AssetBase,
		SiteURL:        mc.SiteURL,
	}, log)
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

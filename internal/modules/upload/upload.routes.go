// Package upload exposes a presigned-upload endpoint (FLAG-14): the primitive AI-Snap's imageRefs and
// menu/item photos need. A client asks for an upload target, PUTs the bytes straight to object storage
// (never through the API), then passes the returned PublicURL as a ref. The storage backend is a
// provider behind a registry seam (mock in dev; S3/R2/GCS in prod) — selectable like every other
// provider, so this is config, not code.
package upload

import (
	"context"
	"log/slog"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
)

// Deps are injected by the composition root. The GENERAL endpoint (POST /uploads, §4A) is auth-only
// (any logged-in user) + rate-limited; the legacy POST /owner/uploads alias keeps its owner+edit-menus
// gate for one release so the owner app keeps working unchanged.
type Deps struct {
	RU          *httpx.ResponseUtil
	Log         *slog.Logger
	Storage     Storage
	Principal   PrincipalFunc
	Auth        gin.HandlerFunc
	RequireEdit gin.HandlerFunc
	// RateLimit throttles the general endpoint (§4A.i). Presigning is cheap but mints a write
	// capability, so URL-minting is capped (the bytes never hit our API). Keyed by user+IP by the
	// composition root. Required for POST /uploads; if nil, the general route is still mounted without
	// a limiter (dev convenience) and a warning is logged.
	RateLimit gin.HandlerFunc
}

type Module struct {
	controller  *controller
	auth        gin.HandlerFunc
	requireEdit gin.HandlerFunc
	rateLimit   gin.HandlerFunc
	log         *slog.Logger
}

func New(d Deps) *Module {
	svc := NewService(d.Storage, d.Log)
	return &Module{
		controller:  newController(svc, d.RU, d.Principal),
		auth:        d.Auth,
		requireEdit: d.RequireEdit,
		rateLimit:   d.RateLimit,
		log:         d.Log,
	}
}

// Init asserts the module's message keys exist (no datastore of its own — the endpoint is stateless).
func (m *Module) Init() error {
	return messages.MustHave(requiredMessageKeys()...)
}

// EnsureReady is the ctx-taking init shape the composition root calls on modules with setup; upload
// has none beyond message assertion, so it just delegates.
func (m *Module) EnsureReady(_ context.Context) error { return m.Init() }

// Register mounts the upload routes. §4A: the canonical endpoint is POST /uploads — any authenticated
// caller (owner/staff/admin), rate-limited — the single "give me an upload URI" primitive any flow
// calls. POST /owner/uploads stays as a thin alias (same handler) for one release so the owner app
// keeps working with no change, then it's retired. Both presign through the same service + storage.
func (m *Module) Register(r *gin.RouterGroup) {
	// General endpoint: auth-only + rate limit, NOT requireEdit.
	general := r.Group("/uploads")
	general.Use(m.auth)
	if m.rateLimit != nil {
		general.Use(m.rateLimit)
	} else if m.log != nil {
		m.log.Warn("upload: POST /uploads mounted WITHOUT a rate limiter (no RateLimit dep)")
	}
	{
		general.POST("", cosmos.RequireAny(catalogue.PermUploadMenuPhoto, catalogue.PermUploadLogo, catalogue.PermUploadAvatar, catalogue.PermUploadAisnap, catalogue.PermUploadSupport), m.controller.presign)
	}

	// Legacy alias (one release): keep the owner+edit-menus gate so the owner app is untouched.
	legacy := r.Group("/owner/uploads")
	legacy.Use(m.auth, m.requireEdit)
	{
		legacy.POST("", cosmos.Require(catalogue.PermUploadMenuPhoto), m.controller.presign)
	}
}

// Presign exposes the presign operation to other modules that front it with their own auth (the AI-Snap
// phone handoff, whose public routes are authorised by a short-lived session token, not a user login).
func (m *Module) Presign(ctx context.Context, businessScope string, req PresignReq) httpx.ServiceResult[PresignView] {
	return m.controller.svc.Presign(ctx, businessScope, req)
}

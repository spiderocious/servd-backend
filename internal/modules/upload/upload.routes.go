// Package upload exposes a presigned-upload endpoint (FLAG-14): the primitive AI-Snap's imageRefs and
// menu/item photos need. A client asks for an upload target, PUTs the bytes straight to object storage
// (never through the API), then passes the returned PublicURL as a ref. The storage backend is a
// provider behind a registry seam (mock in dev; S3/R2/GCS in prod) — selectable like every other
// provider, so this is config, not code.
package upload

import (
	"context"
	"log/slog"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
)

// Deps are injected by the composition root. The endpoint is owner + edit-menus gated at the route
// (the same gate AI-Snap and menu authoring use — uploads today are menu photos).
type Deps struct {
	RU          *httpx.ResponseUtil
	Log         *slog.Logger
	Storage     Storage
	Principal   PrincipalFunc
	Auth        gin.HandlerFunc
	RequireEdit gin.HandlerFunc
}

type Module struct {
	controller  *controller
	auth        gin.HandlerFunc
	requireEdit gin.HandlerFunc
}

func New(d Deps) *Module {
	svc := NewService(d.Storage, d.Log)
	return &Module{
		controller:  newController(svc, d.RU, d.Principal),
		auth:        d.Auth,
		requireEdit: d.RequireEdit,
	}
}

// Init asserts the module's message keys exist (no datastore of its own — the endpoint is stateless).
func (m *Module) Init() error {
	return messages.MustHave(requiredMessageKeys()...)
}

// EnsureReady is the ctx-taking init shape the composition root calls on modules with setup; upload
// has none beyond message assertion, so it just delegates.
func (m *Module) EnsureReady(_ context.Context) error { return m.Init() }

// Register mounts the upload route (FLAG-14).
func (m *Module) Register(r *gin.RouterGroup) {
	g := r.Group("/owner/uploads")
	g.Use(m.auth, m.requireEdit)
	{
		g.POST("", m.controller.presign)
	}
}

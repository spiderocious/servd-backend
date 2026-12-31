// Package cosmos is the one front door for authorization (sprint 022). Every route declares how it is
// governed by wrapping its middleware in exactly one of Require, RequireAny, Public, Self or Capability.
// The declarations read their dependencies from the engine installed once at start-up (Install), so a
// route file stays a plain list of paths and permissions.
package cosmos

import (
	"context"
	"log/slog"
	"sync/atomic"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"servd/backend/internal/cosmos/access"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/platform/codes"
)

// Subject is the signed-in caller as Cosmos needs to see them.
type Subject struct {
	UserID, BusinessID uuid.UUID
	Audience           string
	Realm              string // "" = restaurant, "platform" = operators, "partner", "guest"
	SessionID          string
	Held               access.Set
}

// Deps are the engine's seams (wired in server.go; faked in tests).
type Deps struct {
	// Subject returns the authenticated caller on this request (set by the realm's authenticator).
	Subject func(c *gin.Context) (Subject, bool)
	// Standing reads the live standing (membership active, business active); cached ~5s by the wiring.
	Standing func(ctx context.Context, s Subject) (access.Standing, error)
	// Feature reports whether the business's plan includes a feature (csv_export, refund_approvals, ...).
	Feature func(ctx context.Context, businessID uuid.UUID, feature string) (bool, error)
	// Fail writes the refusal envelope (code + trace id) and the HTTP status.
	Fail func(c *gin.Context, code codes.Code, note string)
	// BranchInTenant reports whether a branch id belongs to the caller's restaurant. Used for every route with a
	// :branchId path parameter: a branch of another restaurant is refused (403, never 404) before any handler runs.
	BranchInTenant func(ctx context.Context, businessID, branchID uuid.UUID) (bool, error)
	Log            *slog.Logger
}

var engine atomic.Pointer[Deps]

// Install sets the engine. Call once from the composition root.
func Install(d Deps) { engine.Store(&d) }

func deps() *Deps { return engine.Load() }

// Decide answers one access question for the caller on this request.
func Decide(c *gin.Context, perm catalogue.Perm) (Subject, access.Decision, bool) {
	d := deps()
	if d == nil || d.Subject == nil {
		return Subject{}, access.Decision{}, false
	}
	sub, ok := d.Subject(c)
	if !ok {
		return Subject{}, access.Decision{}, false
	}
	st := access.ActiveStanding()
	if d.Standing != nil {
		if s, err := d.Standing(c.Request.Context(), sub); err == nil {
			st = s
		} else if d.Log != nil {
			d.Log.Warn("cosmos: standing read failed (blocking)", "err", err.Error())
			st = access.Standing{} // fail closed
		}
	}
	ent := access.Entitlements{Features: map[string]bool{}}
	if cp, ok := catalogue.Get(perm); ok && cp.Requires != "" && d.Feature != nil {
		if on, err := d.Feature(c.Request.Context(), sub.BusinessID, cp.Requires); err == nil && on {
			ent.Features[cp.Requires] = true
		}
	}
	return sub, access.Authorize(sub.Held, perm, ent, st), true
}

func refuse(c *gin.Context, dec access.Decision) {
	d := deps()
	if d != nil && d.Log != nil {
		d.Log.Info("cosmos: refused", "perm", string(dec.Perm), "reason", string(dec.Reason), "code", dec.Code.Identity, "path", c.FullPath())
	}
	if d != nil && d.Fail != nil {
		d.Fail(c, dec.Code, dec.Note)
	} else {
		c.AbortWithStatus(dec.Code.HTTPStatus)
	}
	c.Abort()
}

func unauthorized(c *gin.Context) {
	if d := deps(); d != nil && d.Fail != nil {
		d.Fail(c, codes.Unauthorized, "")
	}
	c.Abort()
}

// tenantScoped refuses a request whose :branchId path parameter is not one of the caller's own branches.
// It runs after the permission is allowed. Operators and partners have no restaurant and are not checked.
func tenantScoped(c *gin.Context, sub Subject) bool {
	d := deps()
	bid := c.Param("branchId")
	if bid == "" || d == nil || d.BranchInTenant == nil || sub.Realm != "" {
		return true
	}
	id, err := uuid.Parse(bid)
	if err == nil {
		if ok, derr := d.BranchInTenant(c.Request.Context(), sub.BusinessID, id); derr == nil && ok {
			return true
		}
	}
	refuse(c, access.Decision{Perm: "", Reason: access.ReasonOutsideTenant, Code: access.CodeOutsideTenant})
	return false
}

// Require lets the request through only if the caller may use the permission right now.
func Require(perm catalogue.Perm) gin.HandlerFunc {
	return func(c *gin.Context) {
		sub, dec, ok := Decide(c, perm)
		if !ok {
			unauthorized(c)
			return
		}
		if !dec.Allowed {
			refuse(c, dec)
			return
		}
		if !tenantScoped(c, sub) {
			return
		}
		c.Next()
	}
}

// RequireAny lets the request through if the caller may use at least one of the permissions
// (used where one route serves several screens).
func RequireAny(perms ...catalogue.Perm) gin.HandlerFunc {
	return func(c *gin.Context) {
		var last access.Decision
		for _, p := range perms {
			sub, dec, ok := Decide(c, p)
			if !ok {
				unauthorized(c)
				return
			}
			if dec.Allowed {
				if !tenantScoped(c, sub) {
					return
				}
				c.Next()
				return
			}
			last = dec
		}
		refuse(c, last)
	}
}

// Public marks a route that needs no sign-in (sign-in itself, webhooks, marketing, status).
func Public() gin.HandlerFunc { return func(c *gin.Context) { c.Next() } }

// Self marks a route any signed-in person may use on their own account. The caller must be signed in;
// what they touch is limited to themselves by the handler.
func Self() gin.HandlerFunc {
	return func(c *gin.Context) {
		d := deps()
		if d == nil || d.Subject == nil {
			unauthorized(c)
			return
		}
		if _, ok := d.Subject(c); !ok {
			unauthorized(c)
			return
		}
		c.Next()
	}
}

// Capability marks a route whose credential is a link or token (guest table, order, call, preview,
// phone hand-off). The handler verifies the token; the kind is recorded for the manifest and the logs.
func Capability(kind string) gin.HandlerFunc {
	return func(c *gin.Context) { c.Set("cosmos.capability", kind); c.Next() }
}

// Allowed reports whether the caller on this request may use a permission right now (plan, standing and
// what they hold). Handlers use it for the parts of a multi-purpose route that need their own permission
// (one settings route saving four different groups of settings, one bulk route with five actions, ...).
func Allowed(c *gin.Context, perm catalogue.Perm) bool {
	_, dec, ok := Decide(c, perm)
	return ok && dec.Allowed
}

// Refuse writes the coded refusal for a permission the caller lacks and aborts the request.
func Refuse(c *gin.Context, perm catalogue.Perm) {
	_, dec, ok := Decide(c, perm)
	if !ok {
		unauthorized(c)
		return
	}
	if !dec.Allowed {
		refuse(c, dec)
	}
}

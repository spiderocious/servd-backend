package aisnap

import (
	"context"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// Repository is the Mongo seam (RFC §3h.ii — AI-Snap jobs live in Mongo). Data access only.
type Repository interface {
	Insert(ctx context.Context, d jobDoc) error
	Get(ctx context.Context, businessID, id string) (jobDoc, bool, error)
	List(ctx context.Context, businessID string, limit int64) ([]jobDoc, error)
	Update(ctx context.Context, d jobDoc) error
	EnsureIndexes(ctx context.Context) error
}

// Vision resolves the active MenuVision provider (global selection) at call time.
type Vision interface {
	Vision(ctx context.Context) (providers.MenuVision, error)
}

// FeatureGate reports whether the business's plan includes AI-Snap (RFC §10g RequireFeature). Wired
// to the subscription module's Service at the composition root (one-way seam, no import).
type FeatureGate interface {
	FeatureEnabled(ctx context.Context, businessID uuid.UUID, feature string) (bool, error)
}

// PublishedItem is one menu item AI-Snap created, as the publisher reports it back.
type PublishedItem struct {
	ID   string
	Name string
}

// MenuPublisher is the one-way seam into the menu module: create/ensure a target group + a category,
// then create the selected dishes as items. Adapted at the composition root from the menu service's
// concrete authoring methods (the public menu.Service interface only exposes PriceLine).
type MenuPublisher interface {
	// EnsureGroup returns a menu group to publish into: the given one if set, else a new
	// "AI-Snap import" group for the business/branch. Returns the group id.
	EnsureGroup(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, groupID *uuid.UUID) (uuid.UUID, error)
	// CreateCategory makes a category under the group and returns its id.
	CreateCategory(ctx context.Context, businessID, groupID uuid.UUID, name string) (uuid.UUID, error)
	// CreateItem makes one item under a category; priceMinor is the base price. Returns id + name.
	CreateItem(ctx context.Context, businessID, groupID, categoryID uuid.UUID, name string, priceMinor int64) (PublishedItem, error)
}

// Outbox enqueues an SSE event in its own tx (the aisnap writes are in Mongo, so the event is a
// standalone enqueue on the Postgres outbox). A one-way seam to the outbox package.
type Outbox interface {
	Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error
}

// controllerService is the owner-facing surface.
type controllerService interface {
	CreateJob(ctx context.Context, businessID uuid.UUID, req CreateJobReq) httpx.ServiceResult[JobView]
	GetJob(ctx context.Context, businessID uuid.UUID, id string) httpx.ServiceResult[JobView]
	ListJobs(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]JobView]
	Publish(ctx context.Context, businessID uuid.UUID, id string, req PublishReq) httpx.ServiceResult[JobView]
}

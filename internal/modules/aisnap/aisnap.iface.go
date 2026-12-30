package aisnap

import (
	"context"

	"servd/backend/internal/platform/ai"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// Repository is the Mongo seam (RFC §3h.ii — AI-Snap jobs live in Mongo). Data access only.
type Repository interface {
	Insert(ctx context.Context, d jobDoc) error
	Get(ctx context.Context, businessID, id string) (jobDoc, bool, error)
	List(ctx context.Context, businessID string, limit int64) ([]jobDoc, error)
	Delete(ctx context.Context, businessID, id string) error
	Update(ctx context.Context, d jobDoc) error
	EnsureIndexes(ctx context.Context) error
}

// AIExtractor is the AI seam (RFC-002): the service calls it to read a menu image into validated
// dishes. It is the platform AIService — which owns provider selection, hard validation, and the
// 3-attempt retry — so this module never names Anthropic and never sees a raw/invalid payload.
// *ai.Service satisfies it.
type AIExtractor interface {
	ExtractMenu(ctx context.Context, req providers.MenuExtractRequest) (ai.MenuExtraction, error)
}

// Enqueuer pushes an extraction job onto the work queue (RFC-002 §3e). CreateJob enqueues and returns
// immediately (no provider call in the request path); the worker pops + runs RunExtraction.
// *queue.Queue satisfies it.
type Enqueuer interface {
	Push(ctx context.Context, payload any) error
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
	// EnsureGroup returns a menu group to publish into: the given one if set, else a new group called
	// `name` (the owner-typed menu name; "AI-Snap import" only when none was given). Returns the group id.
	EnsureGroup(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, groupID *uuid.UUID, name string) (uuid.UUID, error)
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

// WorkerService is the worker-facing surface (RFC-002 §3f): the AI-Snap queue consumer in cmd/worker
// pops an ExtractionJob and calls RunExtraction. *service satisfies it; the worker builds its own
// service via NewService (repo + AI + outbox; the request-only seams — queue/gate/publisher — may be
// nil since RunExtraction never touches them).
type WorkerService interface {
	RunExtraction(ctx context.Context, j ExtractionJob) error
}

// controllerService is the owner-facing surface.
type controllerService interface {
	CreateJob(ctx context.Context, businessID uuid.UUID, req CreateJobReq) httpx.ServiceResult[JobView]
	GetJob(ctx context.Context, businessID uuid.UUID, id string) httpx.ServiceResult[JobView]
	ListJobs(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]JobView]
	Publish(ctx context.Context, businessID uuid.UUID, id string, req PublishReq) httpx.ServiceResult[JobView]

	// Draft sessions (C-05): photos survive a refresh/crash; submitting reads them; a failed read can be retried.
	CreateDraft(ctx context.Context, businessID uuid.UUID, req DraftReq) httpx.ServiceResult[JobView]
	AddPage(ctx context.Context, businessID uuid.UUID, id string, req AddPageReq) httpx.ServiceResult[JobView]
	RemovePage(ctx context.Context, businessID uuid.UUID, id string, index int) httpx.ServiceResult[JobView]
	ReorderPages(ctx context.Context, businessID uuid.UUID, id string, req ReorderReq) httpx.ServiceResult[JobView]
	SubmitDraft(ctx context.Context, businessID uuid.UUID, id string, req SubmitReq) httpx.ServiceResult[JobView]
	RetryJob(ctx context.Context, businessID uuid.UUID, id string) httpx.ServiceResult[JobView]
	DiscardDraft(ctx context.Context, businessID uuid.UUID, id string) httpx.ServiceResult[struct{}]
}

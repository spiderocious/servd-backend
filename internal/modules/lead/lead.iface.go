package lead

import (
	"context"

	"servd/backend/internal/platform/httpx"
)

// Service is the interface other modules depend on (RFC §2b.iv, §9c): callers hold THIS, never
// the concrete service or the repo. Swapping the impl (or splitting the module out later) is a
// one-wiring change with no caller edits.
type Service interface {
	Create(ctx context.Context, in CreateLeadInput) httpx.ServiceResult[LeadView]
}

// Repository is the data-access seam the service depends on (so the service can be tested with
// a fake, and the storage swapped). Repos do Mongo only — no business logic (RFC §2d.ii).
type Repository interface {
	// Insert stores a new lead. It returns ErrDuplicate if a dedupe key collides.
	Insert(ctx context.Context, doc leadDoc) error
	// EnsureIndexes creates the module's indexes idempotently (additive, non-destructive).
	EnsureIndexes(ctx context.Context) error
}

package upload

import (
	"context"

	"servd/backend/internal/platform/providers"
)

// Storage resolves the active BlobStorage provider (global selection) at call time. *providers.Registry
// satisfies it — the module never names a concrete storage backend, so swapping mock→S3/R2 is config.
type Storage interface {
	Storage(ctx context.Context) (providers.BlobStorage, error)
}

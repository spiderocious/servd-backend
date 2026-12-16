package config

import (
	"context"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
)

// Service is the config module's cross-module seam (RFC §3j). The call-module reads the active
// call reasons to validate a guest's reason_id; pricing reads currencies/rates.
type Service interface {
	// ActiveCallReasons returns the active reason set for a business (its own, else platform
	// defaults), Redis-cached. Used by the guest call sheet, the owner report, and call validation.
	ActiveCallReasons(ctx context.Context, businessID uuid.UUID) ([]CallReasonView, error)
}

// Repository is the Postgres persistence seam for reference data.
type Repository interface {
	ListPlatformCallReasons(ctx context.Context) ([]db.CallReason, error)
	ListBusinessCallReasons(ctx context.Context, businessID uuid.UUID) ([]db.CallReason, error)
	CountBusinessCallReasons(ctx context.Context, businessID uuid.UUID) (int64, error)
	CreateCallReason(ctx context.Context, businessID *uuid.UUID, label string, sort int32) (db.CallReason, error)
	GetCallReason(ctx context.Context, id uuid.UUID) (db.CallReason, bool, error)
	UpdateCallReason(ctx context.Context, id uuid.UUID, label string, active bool, sort int32) (db.CallReason, error)
	DeactivateCallReason(ctx context.Context, id uuid.UUID) error

	ListCurrencies(ctx context.Context) ([]db.Currency, error)
	ListExchangeRates(ctx context.Context) ([]db.ExchangeRate, error)
	ListRestaurantTypes(ctx context.Context) ([]db.RestaurantType, error)
	ListGeoStates(ctx context.Context) ([]db.GeoState, error)
}

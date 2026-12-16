package config

import (
	"context"
	"errors"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepo struct{ q *db.Queries }

// NewRepo builds the reference-data repo on a connection pool.
func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{q: db.New(pool)} }

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

func (r *pgRepo) ListPlatformCallReasons(ctx context.Context) ([]db.CallReason, error) {
	return r.q.ListPlatformCallReasons(ctx)
}
func (r *pgRepo) ListBusinessCallReasons(ctx context.Context, businessID uuid.UUID) ([]db.CallReason, error) {
	return r.q.ListBusinessCallReasons(ctx, pgtype.UUID{Bytes: businessID, Valid: true})
}
func (r *pgRepo) CountBusinessCallReasons(ctx context.Context, businessID uuid.UUID) (int64, error) {
	return r.q.CountBusinessCallReasons(ctx, pgtype.UUID{Bytes: businessID, Valid: true})
}
func (r *pgRepo) CreateCallReason(ctx context.Context, businessID *uuid.UUID, label string, sort int32) (db.CallReason, error) {
	return r.q.CreateCallReason(ctx, db.CreateCallReasonParams{BusinessID: optUUID(businessID), Label: label, SortOrder: sort})
}
func (r *pgRepo) GetCallReason(ctx context.Context, id uuid.UUID) (db.CallReason, bool, error) {
	row, err := r.q.GetCallReason(ctx, id)
	if isNoRows(err) {
		return db.CallReason{}, false, nil
	}
	return row, err == nil, err
}
func (r *pgRepo) UpdateCallReason(ctx context.Context, id uuid.UUID, label string, active bool, sort int32) (db.CallReason, error) {
	return r.q.UpdateCallReason(ctx, db.UpdateCallReasonParams{ID: id, Label: label, Active: active, SortOrder: sort})
}
func (r *pgRepo) DeactivateCallReason(ctx context.Context, id uuid.UUID) error {
	return r.q.DeactivateCallReason(ctx, id)
}

func (r *pgRepo) ListCurrencies(ctx context.Context) ([]db.Currency, error) { return r.q.ListCurrencies(ctx) }
func (r *pgRepo) ListExchangeRates(ctx context.Context) ([]db.ExchangeRate, error) {
	return r.q.ListExchangeRates(ctx)
}
func (r *pgRepo) ListRestaurantTypes(ctx context.Context) ([]db.RestaurantType, error) {
	return r.q.ListRestaurantTypes(ctx)
}
func (r *pgRepo) ListGeoStates(ctx context.Context) ([]db.GeoState, error) { return r.q.ListGeoStates(ctx) }

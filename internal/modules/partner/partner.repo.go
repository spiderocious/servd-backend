package partner

import (
	"context"
	"errors"
	"time"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// pgUUID wraps a non-nil uuid as a valid pgtype.UUID (for the nullable referred_by_partner_id column).
func pgUUID(id uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: id, Valid: true} }

type pgRepo struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

// NewRepo builds the Postgres-backed Repository.
func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{pool: pool, q: db.New(pool)} }

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func (r *pgRepo) CreatePartner(ctx context.Context, email, name, work string) (db.Partner, error) {
	return r.q.CreatePartner(ctx, db.CreatePartnerParams{Email: email, Name: name, WorkDescription: work})
}

func (r *pgRepo) GetPartner(ctx context.Context, id uuid.UUID) (db.Partner, bool, error) {
	p, err := r.q.GetPartner(ctx, id)
	if noRows(err) {
		return db.Partner{}, false, nil
	}
	return p, err == nil, err
}

func (r *pgRepo) GetPartnerByEmail(ctx context.Context, email string) (db.Partner, bool, error) {
	p, err := r.q.GetPartnerByEmail(ctx, email)
	if noRows(err) {
		return db.Partner{}, false, nil
	}
	return p, err == nil, err
}

func (r *pgRepo) UpdateProfile(ctx context.Context, id uuid.UUID, name, work string) (db.Partner, error) {
	return r.q.UpdatePartnerProfile(ctx, db.UpdatePartnerProfileParams{ID: id, Name: name, WorkDescription: work})
}

func (r *pgRepo) Close(ctx context.Context, id uuid.UUID) error {
	return r.q.ClosePartner(ctx, id)
}

func (r *pgRepo) CreateReferralCode(ctx context.Context, code string, partnerID uuid.UUID) error {
	_, err := r.q.CreateReferralCode(ctx, db.CreateReferralCodeParams{Code: code, PartnerID: partnerID})
	return err
}

func (r *pgRepo) ActiveReferralCode(ctx context.Context, partnerID uuid.UUID) (string, bool, error) {
	row, err := r.q.GetActiveReferralCodeForPartner(ctx, partnerID)
	if noRows(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return row.Code, true, nil
}

func (r *pgRepo) referralCode(ctx context.Context, code string) (referralLookup, error) {
	row, err := r.q.GetReferralCode(ctx, code)
	if noRows(err) {
		return referralLookup{ok: false}, nil
	}
	if err != nil {
		return referralLookup{}, err
	}
	return referralLookup{partnerID: row.PartnerID, ok: true}, nil
}

func (r *pgRepo) attribute(ctx context.Context, businessID, partnerID uuid.UUID) error {
	return r.q.AttributeBusinessToPartner(ctx, db.AttributeBusinessToPartnerParams{
		BusinessID: businessID, PartnerID: pgUUID(partnerID),
	})
}

func (r *pgRepo) ListRestaurants(ctx context.Context, partnerID uuid.UUID) ([]db.ListPartnerRestaurantsRow, error) {
	return r.q.ListPartnerRestaurants(ctx, pgUUID(partnerID))
}

func (r *pgRepo) CountRestaurants(ctx context.Context, partnerID uuid.UUID) (int64, error) {
	return r.q.CountPartnerRestaurants(ctx, pgUUID(partnerID))
}

func (r *pgRepo) AccrualConfig(ctx context.Context) (int, int, error) {
	row, err := r.q.GetAccrualConfig(ctx)
	if err != nil {
		return 0, 0, err
	}
	return int(row.RateBps), int(row.WindowMonths), nil
}

func (r *pgRepo) SetAccrualConfig(ctx context.Context, rateBps, windowMonths int) (int, int, error) {
	row, err := r.q.UpdateAccrualConfig(ctx, db.UpdateAccrualConfigParams{
		RateBps: int32(rateBps), WindowMonths: int32(windowMonths),
	})
	if err != nil {
		return 0, 0, err
	}
	return int(row.RateBps), int(row.WindowMonths), nil
}

func (r *pgRepo) SumLifetime(ctx context.Context, partnerID uuid.UUID) (int64, error) {
	return r.q.SumPartnerAccruals(ctx, partnerID)
}

func (r *pgRepo) SumSince(ctx context.Context, partnerID uuid.UUID, since interface{}) (int64, error) {
	ts, _ := since.(time.Time)
	return r.q.SumPartnerAccrualsSince(ctx, db.SumPartnerAccrualsSinceParams{PartnerID: partnerID, Since: ts})
}

func (r *pgRepo) AccrualExists(ctx context.Context, orderID uuid.UUID) (bool, error) {
	return r.q.AccrualExists(ctx, orderID)
}

func (r *pgRepo) RecordAccrual(ctx context.Context, orderID, partnerID uuid.UUID, amountMinor int64, currency string) error {
	return r.q.RecordAccrual(ctx, db.RecordAccrualParams{
		OrderID: orderID, PartnerID: partnerID, AmountMinor: amountMinor, Currency: currency,
	})
}

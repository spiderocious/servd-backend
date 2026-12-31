package customer

import (
	"context"
	"errors"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepo struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

// NewRepo builds the Postgres-backed Repository.
func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{pool: pool, q: db.New(pool)} }

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// optSearch turns an empty search into a nil narg (no filter).
func optSearch(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (r *pgRepo) ListCustomers(ctx context.Context, businessID uuid.UUID, search string, limit, offset int32) ([]db.ListCustomersRow, error) {
	return r.q.ListCustomers(ctx, db.ListCustomersParams{
		BusinessID: businessID,
		Search:     optSearch(search),
		Lim:        limit,
		RowOffset:  offset,
	})
}

func (r *pgRepo) CountCustomers(ctx context.Context, businessID uuid.UUID, search string) (int64, error) {
	return r.q.CountCustomers(ctx, db.CountCustomersParams{BusinessID: businessID, Search: optSearch(search)})
}

func (r *pgRepo) GetHeader(ctx context.Context, businessID uuid.UUID, phone string) (db.GetCustomerHeaderRow, bool, error) {
	row, err := r.q.GetCustomerHeader(ctx, db.GetCustomerHeaderParams{BusinessID: businessID, Phone: &phone})
	if noRows(err) {
		return db.GetCustomerHeaderRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) ListOrders(ctx context.Context, businessID uuid.UUID, phone string, limit, offset int32) ([]db.ListCustomerOrdersRow, error) {
	return r.q.ListCustomerOrders(ctx, db.ListCustomerOrdersParams{
		BusinessID: businessID, Phone: &phone, Lim: limit, RowOffset: offset,
	})
}

func (r *pgRepo) CountOrders(ctx context.Context, businessID uuid.UUID, phone string) (int64, error) {
	return r.q.CountCustomerOrders(ctx, db.CountCustomerOrdersParams{BusinessID: businessID, Phone: &phone})
}

func (r *pgRepo) ListUsualItems(ctx context.Context, businessID uuid.UUID, phone string, limit int32) ([]db.ListCustomerUsualItemsRow, error) {
	return r.q.ListCustomerUsualItems(ctx, db.ListCustomerUsualItemsParams{BusinessID: businessID, Phone: &phone, Lim: limit})
}

func (r *pgRepo) UsualTable(ctx context.Context, businessID uuid.UUID, phone string) (db.CustomerUsualTableRow, error) {
	row, err := r.q.CustomerUsualTable(ctx, db.CustomerUsualTableParams{BusinessID: businessID, Phone: &phone})
	if noRows(err) {
		return db.CustomerUsualTableRow{}, nil
	}
	return row, err
}

func (r *pgRepo) ListNotes(ctx context.Context, businessID uuid.UUID, phone string, limit int32) ([]db.ListCustomerNotesRow, error) {
	return r.q.ListCustomerNotes(ctx, db.ListCustomerNotesParams{BusinessID: businessID, Phone: &phone, Lim: limit})
}

func (r *pgRepo) DeletePII(ctx context.Context, businessID uuid.UUID, phone string) (int64, error) {
	return r.q.DeleteCustomerPII(ctx, db.DeleteCustomerPIIParams{BusinessID: businessID, Phone: &phone})
}

package customer

import (
	"context"
	"errors"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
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

// pgUUID wraps an optional uuid for a nullable sqlc pgtype.UUID arg.
func pgUUID(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *id, Valid: true}
}

func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (r *pgRepo) ListOrders(ctx context.Context, businessID uuid.UUID, phone string, f OrderFilter, limit, offset int32) ([]db.ListCustomerOrdersRow, error) {
	return r.q.ListCustomerOrders(ctx, db.ListCustomerOrdersParams{
		BusinessID:   businessID,
		Phone:        &phone,
		Search:       optStr(f.Search),
		Since:        f.Since,
		Until:        f.Until,
		TableID:      pgUUID(f.TableID),
		PaymentState: optStr(f.PaymentState),
		Lim:          limit,
		RowOffset:    offset,
	})
}

func (r *pgRepo) CountOrders(ctx context.Context, businessID uuid.UUID, phone string, f OrderFilter) (int64, error) {
	return r.q.CountCustomerOrders(ctx, db.CountCustomerOrdersParams{
		BusinessID:   businessID,
		Phone:        &phone,
		Search:       optStr(f.Search),
		Since:        f.Since,
		Until:        f.Until,
		TableID:      pgUUID(f.TableID),
		PaymentState: optStr(f.PaymentState),
	})
}

func (r *pgRepo) ListOrderTables(ctx context.Context, businessID uuid.UUID, phone string) ([]db.ListCustomerOrderTablesRow, error) {
	return r.q.ListCustomerOrderTables(ctx, db.ListCustomerOrderTablesParams{BusinessID: businessID, Phone: &phone})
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

func (r *pgRepo) ListStaffNotes(ctx context.Context, businessID uuid.UUID, phone string, limit int32) ([]db.ListCustomerStaffNotesRow, error) {
	return r.q.ListCustomerStaffNotes(ctx, db.ListCustomerStaffNotesParams{BusinessID: businessID, Phone: phone, Lim: limit})
}

func (r *pgRepo) CreateStaffNote(ctx context.Context, businessID, authorID uuid.UUID, phone, body string) (db.CreateCustomerStaffNoteRow, error) {
	return r.q.CreateCustomerStaffNote(ctx, db.CreateCustomerStaffNoteParams{
		BusinessID: businessID, Phone: phone, AuthorUserID: authorID, Body: body,
	})
}

// authorNameFor resolves a just-created note's author display name (the create query returns only the
// row; the thread read resolves names via the join, so for the create response we fetch the name once).
func (r *pgRepo) authorNameFor(ctx context.Context, authorID uuid.UUID) (string, error) {
	row, err := r.q.GetUserByID(ctx, authorID)
	if noRows(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return row.Name, nil
}

func (r *pgRepo) DeleteStaffNotes(ctx context.Context, businessID uuid.UUID, phone string) (int64, error) {
	return r.q.DeleteCustomerStaffNotes(ctx, db.DeleteCustomerStaffNotesParams{BusinessID: businessID, Phone: phone})
}

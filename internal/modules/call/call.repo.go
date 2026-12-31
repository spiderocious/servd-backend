package call

import (
	"context"
	"errors"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepo struct {
	pool *pgxpool.Pool
	q    *db.Queries
	tx   pgx.Tx
}

func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{pool: pool, q: db.New(pool)} }

func (r *pgRepo) Tx(ctx context.Context, fn func(Repository) error) error {
	if r.pool == nil {
		return fn(r)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := fn(&pgRepo{pool: nil, q: r.q.WithTx(tx), tx: tx}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *pgRepo) Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error {
	if r.tx == nil {
		return errors.New("call: Enqueue must be called inside Tx")
	}
	return outbox.Enqueue(ctx, r.tx, kind, businessID, branchID, payload)
}

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func (r *pgRepo) CreateCall(ctx context.Context, p db.CreateCallParams) (db.Call, error) {
	return r.q.CreateCall(ctx, p)
}

func (r *pgRepo) GetCall(ctx context.Context, businessID, id uuid.UUID) (db.Call, bool, error) {
	c, err := r.q.GetCall(ctx, db.GetCallParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Call{}, false, nil
	}
	return c, err == nil, err
}

func (r *pgRepo) GetCallPublic(ctx context.Context, id uuid.UUID) (db.Call, bool, error) {
	c, err := r.q.GetCallPublic(ctx, id)
	if noRows(err) {
		return db.Call{}, false, nil
	}
	return c, err == nil, err
}

func (r *pgRepo) LastGuestCallForTable(ctx context.Context, tableID uuid.UUID) (db.Call, bool, error) {
	c, err := r.q.LastGuestCallForTable(ctx, pgtype.UUID{Bytes: tableID, Valid: true})
	if noRows(err) {
		return db.Call{}, false, nil
	}
	return c, err == nil, err
}

func (r *pgRepo) ListCallsForBranch(ctx context.Context, businessID, branchID uuid.UUID, status *string, viewer *uuid.UUID, limit int32) ([]db.Call, error) {
	return r.q.ListCallsForBranch(ctx, db.ListCallsForBranchParams{BusinessID: businessID, BranchID: branchID, Status: status, Viewer: optUUID(viewer), Lim: limit})
}

func (r *pgRepo) CountShiftStaffNotPassed(ctx context.Context, businessID, branchID, callID uuid.UUID) (int, error) {
	n, err := r.q.CountShiftStaffNotPassed(ctx, db.CountShiftStaffNotPassedParams{BusinessID: businessID, BranchID: branchID, CallID: callID})
	return int(n), err
}

// AcceptCall returns ok=false when 0 rows changed (someone else already took it).
func (r *pgRepo) AcceptCall(ctx context.Context, businessID, id, acceptedBy uuid.UUID) (db.Call, bool, error) {
	c, err := r.q.AcceptCall(ctx, db.AcceptCallParams{AcceptedBy: pgtype.UUID{Bytes: acceptedBy, Valid: true}, ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Call{}, false, nil
	}
	return c, err == nil, err
}

func (r *pgRepo) PassCall(ctx context.Context, businessID, id uuid.UUID) (db.Call, bool, error) {
	c, err := r.q.PassCall(ctx, db.PassCallParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Call{}, false, nil
	}
	return c, err == nil, err
}

func (r *pgRepo) DoneCall(ctx context.Context, businessID, id uuid.UUID) (db.Call, bool, error) {
	c, err := r.q.DoneCall(ctx, db.DoneCallParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Call{}, false, nil
	}
	return c, err == nil, err
}

func (r *pgRepo) CancelCall(ctx context.Context, businessID, id uuid.UUID) (db.Call, bool, error) {
	c, err := r.q.CancelCall(ctx, db.CancelCallParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Call{}, false, nil
	}
	return c, err == nil, err
}

func (r *pgRepo) CancelCallPublic(ctx context.Context, id uuid.UUID) (db.Call, bool, error) {
	c, err := r.q.CancelCallPublic(ctx, id)
	if noRows(err) {
		return db.Call{}, false, nil
	}
	return c, err == nil, err
}

func (r *pgRepo) RecordPass(ctx context.Context, callID, staffID uuid.UUID, reason *string) error {
	return r.q.RecordPass(ctx, db.RecordPassParams{CallID: callID, StaffID: staffID, Reason: reason})
}

func (r *pgRepo) ReasonLabel(ctx context.Context, reasonID uuid.UUID) (string, bool, error) {
	l, err := r.q.CallReasonLabel(ctx, reasonID)
	if noRows(err) {
		return "", false, nil
	}
	return l, err == nil, err
}

// GuestDetails resolves the guest-facing display strings for a call. Failures leave a field empty: the
// guest modal degrades to generic copy rather than failing the request.
func (r *pgRepo) GuestDetails(ctx context.Context, c db.Call) (string, string, string) {
	var reason, table, waiter string
	if c.ReasonID.Valid {
		if l, err := r.q.CallReasonLabel(ctx, uuid.UUID(c.ReasonID.Bytes)); err == nil {
			reason = l
		}
	}
	if c.TableID.Valid {
		if l, err := r.q.CallTableLabel(ctx, uuid.UUID(c.TableID.Bytes)); err == nil {
			table = l
		}
	}
	if c.AcceptedBy.Valid {
		if n, err := r.q.CallStaffName(ctx, uuid.UUID(c.AcceptedBy.Bytes)); err == nil {
			waiter = n
		}
	}
	return reason, table, waiter
}

func (r *pgRepo) ReasonVisible(ctx context.Context, businessID, reasonID uuid.UUID) (bool, error) {
	return r.q.CallReasonVisible(ctx, db.CallReasonVisibleParams{ID: reasonID, BusinessID: pgtype.UUID{Bytes: businessID, Valid: true}})
}

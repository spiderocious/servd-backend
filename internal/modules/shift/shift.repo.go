package shift

import (
	"context"
	"errors"
	"time"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepo struct {
	q *db.Queries
}

func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{q: db.New(pool)} }

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// IsUniqueViolation detects Postgres unique_violation (23505) — the one-live-shift-per-user index.
func (r *pgRepo) IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

func (r *pgRepo) ScheduleShift(ctx context.Context, businessID, userID, branchID uuid.UUID, start, end *time.Time, areas []string) (db.Shift, error) {
	return r.q.ScheduleShift(ctx, db.ScheduleShiftParams{
		BusinessID: businessID, UserID: userID, BranchID: branchID,
		ScheduledStart: start, ScheduledEnd: end, AreasPlanned: areas,
	})
}

func (r *pgRepo) GetShift(ctx context.Context, businessID, id uuid.UUID) (db.Shift, bool, error) {
	s, err := r.q.GetShift(ctx, db.GetShiftParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Shift{}, false, nil
	}
	return s, err == nil, err
}

func (r *pgRepo) UpdateScheduled(ctx context.Context, businessID, id uuid.UUID, start, end *time.Time, areas []string) (db.Shift, bool, error) {
	s, err := r.q.UpdateScheduledShift(ctx, db.UpdateScheduledShiftParams{
		ScheduledStart: start, ScheduledEnd: end, AreasPlanned: areas, ID: id, BusinessID: businessID,
	})
	if noRows(err) {
		return db.Shift{}, false, nil
	}
	return s, err == nil, err
}

func (r *pgRepo) DeleteScheduled(ctx context.Context, businessID, id uuid.UUID) error {
	return r.q.DeleteScheduledShift(ctx, db.DeleteScheduledShiftParams{ID: id, BusinessID: businessID})
}

func (r *pgRepo) ListScheduled(ctx context.Context, businessID, branchID uuid.UUID, from, to *time.Time) ([]db.Shift, error) {
	return r.q.ListScheduledShifts(ctx, db.ListScheduledShiftsParams{BusinessID: businessID, BranchID: branchID, FromTs: from, ToTs: to})
}

func (r *pgRepo) CurrentForUser(ctx context.Context, userID uuid.UUID) (db.Shift, bool, error) {
	s, err := r.q.CurrentShiftForUser(ctx, userID)
	if noRows(err) {
		return db.Shift{}, false, nil
	}
	return s, err == nil, err
}

func (r *pgRepo) NextScheduledForUser(ctx context.Context, userID uuid.UUID) (db.Shift, bool, error) {
	s, err := r.q.NextScheduledShiftForUser(ctx, userID)
	if noRows(err) {
		return db.Shift{}, false, nil
	}
	return s, err == nil, err
}

func (r *pgRepo) StartScheduled(ctx context.Context, businessID, id uuid.UUID, areas []string) (db.Shift, bool, error) {
	s, err := r.q.StartShift(ctx, db.StartShiftParams{AreasTonight: areas, ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Shift{}, false, nil
	}
	return s, err == nil, err
}

func (r *pgRepo) StartAdhoc(ctx context.Context, businessID, userID, branchID uuid.UUID, areas []string) (db.Shift, bool, error) {
	s, err := r.q.StartAdhocShift(ctx, db.StartAdhocShiftParams{BusinessID: businessID, UserID: userID, BranchID: branchID, AreasTonight: areas})
	if err != nil {
		return db.Shift{}, false, err
	}
	return s, true, nil
}

func (r *pgRepo) Break(ctx context.Context, businessID, id uuid.UUID, coverUserID *uuid.UUID, minutes *int32) (db.Shift, bool, error) {
	s, err := r.q.BreakShift(ctx, db.BreakShiftParams{CoverUserID: optUUID(coverUserID), BreakMinutes: minutes, ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Shift{}, false, nil
	}
	return s, err == nil, err
}

func (r *pgRepo) Resume(ctx context.Context, businessID, id uuid.UUID) (db.Shift, bool, error) {
	s, err := r.q.ResumeShift(ctx, db.ResumeShiftParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Shift{}, false, nil
	}
	return s, err == nil, err
}

func (r *pgRepo) End(ctx context.Context, businessID, id uuid.UUID, handoverUserID *uuid.UUID) (db.Shift, bool, error) {
	s, err := r.q.EndShift(ctx, db.EndShiftParams{HandoverUserID: optUUID(handoverUserID), ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Shift{}, false, nil
	}
	return s, err == nil, err
}

// ListActiveForBranch (GAP 10) returns everyone currently on shift at a branch, with display names,
// for the roster/cover/hand-off pickers.
func (r *pgRepo) ListActiveForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.ListActiveShiftsForBranchRow, error) {
	return r.q.ListActiveShiftsForBranch(ctx, db.ListActiveShiftsForBranchParams{BusinessID: businessID, BranchID: branchID})
}

// UserInBusiness reports whether the user belongs to the business (tenant guard, F-010).
func (r *pgRepo) UserInBusiness(ctx context.Context, businessID, userID uuid.UUID) (bool, error) {
	return r.q.ShiftUserInBusiness(ctx, db.ShiftUserInBusinessParams{UserID: userID, BusinessID: businessID})
}

// BranchInBusiness reports whether the branch belongs to the business (tenant guard, F-010).
func (r *pgRepo) BranchInBusiness(ctx context.Context, businessID, branchID uuid.UUID) (bool, error) {
	return r.q.ShiftBranchInBusiness(ctx, db.ShiftBranchInBusinessParams{BranchID: branchID, BusinessID: businessID})
}

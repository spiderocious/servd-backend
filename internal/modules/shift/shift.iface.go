package shift

import (
	"context"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// Repository is the Postgres persistence seam for the shift domain. The one-live-shift-per-user
// invariant is a partial unique index; the repo surfaces its violation as a typed conflict.
type Repository interface {
	ScheduleShift(ctx context.Context, businessID, userID, branchID uuid.UUID, start, end *time.Time, areas []string) (db.Shift, error)
	GetShift(ctx context.Context, businessID, id uuid.UUID) (db.Shift, bool, error)
	UpdateScheduled(ctx context.Context, businessID, id uuid.UUID, start, end *time.Time, areas []string) (db.Shift, bool, error)
	DeleteScheduled(ctx context.Context, businessID, id uuid.UUID) error
	ListScheduled(ctx context.Context, businessID, branchID uuid.UUID, from, to *time.Time) ([]db.Shift, error)
	// Tenant guards for Schedule: user and branch must belong to the caller's business (F-010).
	UserInBusiness(ctx context.Context, businessID, userID uuid.UUID) (bool, error)
	BranchInBusiness(ctx context.Context, businessID, branchID uuid.UUID) (bool, error)

	CurrentForUser(ctx context.Context, userID uuid.UUID) (db.Shift, bool, error)
	NextScheduledForUser(ctx context.Context, userID uuid.UUID) (db.Shift, bool, error)

	StartScheduled(ctx context.Context, businessID, id uuid.UUID, areas []string) (db.Shift, bool, error)
	StartAdhoc(ctx context.Context, businessID, userID, branchID uuid.UUID, areas []string) (db.Shift, bool, error)
	Break(ctx context.Context, businessID, id uuid.UUID, coverUserID *uuid.UUID, minutes *int32) (db.Shift, bool, error)
	Resume(ctx context.Context, businessID, id uuid.UUID) (db.Shift, bool, error)
	End(ctx context.Context, businessID, id uuid.UUID, handoverUserID *uuid.UUID) (db.Shift, bool, error)
	ListActiveForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.ListActiveShiftsForBranchRow, error)

	// IsUniqueViolation reports whether an error is the one-live-shift-per-user conflict.
	IsUniqueViolation(err error) bool
}

// controllerService is the full in-process surface the controllers call.
type controllerService interface {
	// owner schedule
	Schedule(ctx context.Context, businessID uuid.UUID, req ScheduleReq) httpx.ServiceResult[ShiftView]
	ListSchedule(ctx context.Context, businessID, branchID uuid.UUID, from, to string) httpx.ServiceResult[[]ShiftView]
	UpdateSchedule(ctx context.Context, businessID, id uuid.UUID, req ScheduleReq) httpx.ServiceResult[ShiftView]
	DeleteSchedule(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[ShiftView]

	// waiter me
	Me(ctx context.Context, userID uuid.UUID) httpx.ServiceResult[MeView]
	Start(ctx context.Context, businessID, userID uuid.UUID, req StartReq) httpx.ServiceResult[ShiftView]
	Break(ctx context.Context, businessID, userID uuid.UUID, req BreakReq) httpx.ServiceResult[ShiftView]
	Resume(ctx context.Context, businessID, userID uuid.UUID) httpx.ServiceResult[ShiftView]
	End(ctx context.Context, businessID, userID uuid.UUID, req EndReq) httpx.ServiceResult[ShiftView]

	// roster (GAP 10)
	Roster(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]RosterEntryView]
}

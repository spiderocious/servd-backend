package call

import (
	"context"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// GuestScope is the resolved table-token scope a guest call is raised in (same shape menu/order use).
type GuestScope struct {
	BusinessID uuid.UUID
	BranchID   uuid.UUID
	TableID    uuid.UUID
	AreaID     *uuid.UUID // the table's area, when known — drives waiter routing
}

// TokenResolver resolves a guest table token to its scope. The composition root adapts identity +
// the table's area into this.
type TokenResolver interface {
	Resolve(ctx context.Context, token string) (GuestScope, bool)
}

// Repository is the Postgres persistence seam for the call domain.
type Repository interface {
	Tx(ctx context.Context, fn func(Repository) error) error
	Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error

	CreateCall(ctx context.Context, p db.CreateCallParams) (db.Call, error)
	GetCall(ctx context.Context, businessID, id uuid.UUID) (db.Call, bool, error)
	GetCallPublic(ctx context.Context, id uuid.UUID) (db.Call, bool, error)
	LastGuestCallForTable(ctx context.Context, tableID uuid.UUID) (db.Call, bool, error)
	ListCallsForBranch(ctx context.Context, businessID, branchID uuid.UUID, status *string, viewer *uuid.UUID, limit int32) ([]db.Call, error)

	AcceptCall(ctx context.Context, businessID, id, acceptedBy uuid.UUID) (db.Call, bool, error)
	PassCall(ctx context.Context, businessID, id uuid.UUID) (db.Call, bool, error)
	DoneCall(ctx context.Context, businessID, id uuid.UUID) (db.Call, bool, error)
	CancelCall(ctx context.Context, businessID, id uuid.UUID) (db.Call, bool, error)
	CancelCallPublic(ctx context.Context, id uuid.UUID) (db.Call, bool, error)
	RecordPass(ctx context.Context, callID, staffID uuid.UUID, reason *string) error
	// CountShiftStaffNotPassed: on-shift staff at the branch who have not passed this call (A-04).
	CountShiftStaffNotPassed(ctx context.Context, businessID, branchID, callID uuid.UUID) (int, error)

	ReasonLabel(ctx context.Context, reasonID uuid.UUID) (string, bool, error)
	// ReasonVisible: the reason is a platform default or this restaurant's own (never another restaurant's).
	ReasonVisible(ctx context.Context, businessID, reasonID uuid.UUID) (bool, error)
	// GuestDetails resolves the display strings the guest modal shows for a call: the reason's label, the
	// table's label and the accepting waiter's name. Each is best-effort ("" when unknown).
	GuestDetails(ctx context.Context, c db.Call) (reasonLabel, tableLabel, waiter string)
}

// controllerService is the full in-process surface the controllers call.
type controllerService interface {
	CreateGuestCall(ctx context.Context, token string, req CreateCallReq) httpx.ServiceResult[CallGuestView]
	TrackCall(ctx context.Context, id uuid.UUID) httpx.ServiceResult[CallGuestView]
	CancelGuestCall(ctx context.Context, id uuid.UUID) httpx.ServiceResult[CallGuestView]

	CreateKitchenCall(ctx context.Context, businessID, branchID uuid.UUID, tableID, areaID, linkedOrderID *uuid.UUID, note *string) httpx.ServiceResult[CallView]

	ListCalls(ctx context.Context, businessID, branchID uuid.UUID, viewer uuid.UUID, status string) httpx.ServiceResult[[]CallView]
	GetCall(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[CallView]
	AcceptCall(ctx context.Context, businessID, userID, id uuid.UUID) httpx.ServiceResult[CallView]
	PassCall(ctx context.Context, businessID, userID, id uuid.UUID, reason *string) httpx.ServiceResult[CallView]
	DoneCall(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[CallView]
	CancelCall(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[CallView]
}

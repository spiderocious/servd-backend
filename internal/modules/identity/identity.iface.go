package identity

import (
	"context"
	"time"

	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// Service is the identity contract other modules depend on (RFC §9c). Only the seams other
// modules actually need are exported here; signup/OTP/login live on the concrete service and are
// reached through the controller, not cross-module.
type Service interface {
	// ResolveTableToken turns a guest QR token into the business/branch/table scope it maps to.
	// Used by the order + call modules to scope a guest request. Cross-module seam.
	ResolveTableToken(ctx context.Context, token string) httpx.ServiceResult[GuestScope]

	// GetUser loads a user (tenant-scoped) with their effective permissions. Used by the auth
	// middleware to rebuild a principal and by staff/admin modules.
	GetUser(ctx context.Context, businessID, userID uuid.UUID) httpx.ServiceResult[UserView]

	// PermissionsFor returns the effective permission set for a user (owner → all; staff → role).
	PermissionsFor(ctx context.Context, businessID, userID uuid.UUID) ([]string, error)
}

// Repository is the identity persistence seam (Postgres via sqlc). The service holds this, never
// the generated Queries directly, so the datastore stays swappable and testable.
type Repository interface {
	// Tx runs fn inside a single Postgres transaction, giving it a repo bound to that tx.
	// Signup provisions business+branch+role+user+credentials atomically through this.
	Tx(ctx context.Context, fn func(r Repository) error) error

	// Enqueue writes a transactional-outbox event. Must be called on a tx-bound repo (inside Tx)
	// so the event is durable only if the surrounding change commits (RFC §4h.i).
	Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error

	CreateBusiness(ctx context.Context, name, slug string, typ *string, tz, currency string) (BusinessRow, error)
	CreateBranch(ctx context.Context, businessID uuid.UUID, name string, state, lga *string, isDefault bool) (BranchRow, error)
	GetDefaultBranch(ctx context.Context, businessID uuid.UUID) (BranchRow, bool, error)
	CreateRole(ctx context.Context, businessID uuid.UUID, name, kind string, perms []string, branchOnly bool, description *string, apps []string) (RoleRow, error)
	CreateUser(ctx context.Context, p NewUser) (UserRow, error)
	UpsertCredentials(ctx context.Context, userID uuid.UUID, passwordHash, pinHash *string) error

	GetUser(ctx context.Context, businessID, userID uuid.UUID) (UserRow, bool, error)
	GetUserByEmail(ctx context.Context, businessID uuid.UUID, email string) (UserRow, bool, error)
	FindUserByEmailAnyBusiness(ctx context.Context, email string) (UserRow, bool, error)
	ListUsers(ctx context.Context, businessID uuid.UUID) ([]UserRow, error)
	UpdateStaff(ctx context.Context, businessID, userID uuid.UUID, p StaffPatch) (UserRow, bool, error)
	DeleteStaff(ctx context.Context, businessID, userID uuid.UUID) (int64, error)
	GetRolePerms(ctx context.Context, businessID, roleID uuid.UUID) ([]string, error)

	GetCredentials(ctx context.Context, userID uuid.UUID) (CredentialRow, bool, error)
	SetPinHash(ctx context.Context, userID uuid.UUID, pinHash string) error
	BumpPinFail(ctx context.Context, userID uuid.UUID) (fails int32, locked bool, err error)
	UnlockPin(ctx context.Context, userID uuid.UUID) error
	SetPassword(ctx context.Context, userID uuid.UUID, passwordHash string) error       // #1
	StageTotpSecret(ctx context.Context, userID uuid.UUID, secret string) error         // #2
	EnableTotp(ctx context.Context, userID uuid.UUID, backupCodeHashes []string) error  // #2
	SetBackupCodes(ctx context.Context, userID uuid.UUID, backupCodeHashes []string) error // #2
	DisableTotp(ctx context.Context, userID uuid.UUID) error                            // #2

	TouchLastSeen(ctx context.Context, userID uuid.UUID) error // #8 last-active stamp
	// #11 staff branch scoping
	CountBranchesInBusiness(ctx context.Context, businessID uuid.UUID, branchIDs []uuid.UUID) (int, error)
	SetUserBranches(ctx context.Context, userID uuid.UUID, branchIDs []uuid.UUID) error
	ListUserBranches(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error)
	ListUserBranchesForUsers(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error)
	CreateSession(ctx context.Context, p NewSession) (SessionRow, error)
	GetSessionByRefresh(ctx context.Context, refreshHash string) (SessionRow, bool, error)
	RotateSession(ctx context.Context, id uuid.UUID, newHash string, expiresAt time.Time) (SessionRow, error)
	RevokeSession(ctx context.Context, id, userID uuid.UUID) error
	ListSessions(ctx context.Context, userID uuid.UUID) ([]SessionListRow, error)       // #4
	RevokeOtherSessions(ctx context.Context, userID, keepID uuid.UUID) error            // #4

	ListRoles(ctx context.Context, businessID uuid.UUID) ([]RoleRow, error)
	CountCustomRoles(ctx context.Context, businessID uuid.UUID) (int64, error)
	GetRole(ctx context.Context, businessID, roleID uuid.UUID) (RoleRow, bool, error)
	UpdateRole(ctx context.Context, businessID, roleID uuid.UUID, name string, perms []string, branchOnly bool, description *string, apps []string) (RoleRow, error)

	ResolveTableToken(ctx context.Context, token string) (TableTokenRow, bool, error)
}

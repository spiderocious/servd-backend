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
	// LockSeats takes a per-restaurant advisory lock for the rest of the transaction, so two people can't take
	// the last seat at once (seat check + write become one serialized step).
	LockSeats(ctx context.Context, businessID uuid.UUID) error

	// Enqueue writes a transactional-outbox event. Must be called on a tx-bound repo (inside Tx)
	// so the event is durable only if the surrounding change commits (RFC §4h.i).
	Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error

	CreateBusiness(ctx context.Context, name, slug string, typ *string, tz, currency string) (BusinessRow, error)
	// CreateBusinessCopy provisions a new business copying the SOURCE's profile (type/cuisine/currency/
	// timezone/logo) with a fresh name + slug — the add-a-branch copy-over (sprint 021 D6).
	CreateBusinessCopy(ctx context.Context, name, slug string, sourceID uuid.UUID) (BusinessRow, error)
	CreateBranch(ctx context.Context, businessID uuid.UUID, name string, state, lga *string, isDefault bool) (BranchRow, error)
	GetDefaultBranch(ctx context.Context, businessID uuid.UUID) (BranchRow, bool, error)
	CreateRole(ctx context.Context, businessID uuid.UUID, name, kind string, perms []string, branchOnly bool, description *string, apps []string) (RoleRow, error)
	CreateUser(ctx context.Context, p NewUser) (UserRow, error)
	UpsertCredentials(ctx context.Context, userID uuid.UUID, passwordHash, pinHash *string) error

	// Identities (sprint 021): the global person above memberships.
	CreateIdentity(ctx context.Context, email, name string, phone *string) (IdentityRow, error)
	GetIdentity(ctx context.Context, id uuid.UUID) (IdentityRow, bool, error)
	FindIdentityByEmail(ctx context.Context, email string) (IdentityRow, bool, error)
	UpdateIdentity(ctx context.Context, id uuid.UUID, name string, phone *string) (IdentityRow, error)
	// FindOrCreateIdentity returns the identity for an email, creating it if absent. created=true when
	// a new row was inserted (so the caller can decide "new signup" vs "link to existing", D13).
	FindOrCreateIdentity(ctx context.Context, email, name string, phone *string) (row IdentityRow, created bool, err error)
	ListMembershipsForIdentity(ctx context.Context, identityID uuid.UUID) ([]MembershipRow, error)
	// HasDisabledMembership reports whether the identity has a disabled (non-active) membership (F-001).
	HasDisabledMembership(ctx context.Context, identityID uuid.UUID) (bool, error)
	CountMembershipsForIdentity(ctx context.Context, identityID uuid.UUID) (int64, error)

	// Cosmos (sprint 022): one membership holds a SET of roles, plus per-person extras and removals.
	MembershipRoleIDs(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error)
	SetMembershipRoles(ctx context.Context, userID uuid.UUID, roleIDs []uuid.UUID) error
	MembershipGrants(ctx context.Context, userID uuid.UUID) ([]GrantRow, error)
	UpsertMembershipGrant(ctx context.Context, userID uuid.UUID, permission, effect string, grantedBy *uuid.UUID, note *string) error
	DeleteMembershipGrant(ctx context.Context, userID uuid.UUID, permission string) error
	SetStatusNote(ctx context.Context, userID uuid.UUID, note *string) error
	SetRoleTemplate(ctx context.Context, businessID, roleID uuid.UUID, key string, version int) error
	// FindMembershipWithRole resolves the exact (identity, business, role) access row; found=false when
	// this identity has no such membership (used to reject only a true duplicate on invite, D13).
	FindMembershipWithRole(ctx context.Context, identityID, businessID, roleID uuid.UUID) (UserRow, bool, error)
	// FindMembership resolves the (identity, business) membership (first row if the identity holds several
	// roles there). Used by Authorize to key a handoff code on the picked access (F3).
	FindMembership(ctx context.Context, identityID, businessID uuid.UUID) (UserRow, bool, error)
	// UpsertCredentialsByIdentity creates/updates the person's credential row (sprint 021 — creds move
	// off the per-business user row onto the identity). Used alongside the user_id variant while readers
	// are swapped.
	UpsertCredentialsByIdentity(ctx context.Context, identityID uuid.UUID, passwordHash, pinHash *string) error
	GetCredentialsByIdentity(ctx context.Context, identityID uuid.UUID) (CredentialRow, bool, error)

	// Onboarding wizard progress (sprint 021 F6).
	CreateOnboardingProgress(ctx context.Context, businessID uuid.UUID) error
	GetOnboardingProgress(ctx context.Context, businessID uuid.UUID) (OnboardingProgressRow, bool, error)
	SetOnboardingProgress(ctx context.Context, businessID uuid.UUID, currentStep string, stepsDone []string, completedAt *time.Time) (OnboardingProgressRow, error)
	GetBusiness(ctx context.Context, businessID uuid.UUID) (BusinessRow, bool, error)

	GetUser(ctx context.Context, businessID, userID uuid.UUID) (UserRow, bool, error)
	// GetUserByID fetches a membership by id alone (no tenant scope) — the caller already holds the authed
	// uid. Used to resolve a user → its identity_id (sprint 021: in-app "my accesses" switcher, credential
	// shims).
	GetUserByID(ctx context.Context, userID uuid.UUID) (UserRow, bool, error)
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
	SetPassword(ctx context.Context, userID uuid.UUID, passwordHash string) error          // #1
	StageTotpSecret(ctx context.Context, userID uuid.UUID, secret string) error            // #2
	EnableTotp(ctx context.Context, userID uuid.UUID, backupCodeHashes []string) error     // #2
	SetBackupCodes(ctx context.Context, userID uuid.UUID, backupCodeHashes []string) error // #2
	DisableTotp(ctx context.Context, userID uuid.UUID) error                               // #2

	TouchLastSeen(ctx context.Context, userID uuid.UUID) error // #8 last-active stamp
	// #11 staff branch scoping
	CountBranchesInBusiness(ctx context.Context, businessID uuid.UUID, branchIDs []uuid.UUID) (int, error)
	SetUserBranches(ctx context.Context, userID uuid.UUID, branchIDs []uuid.UUID) error
	ListUserBranches(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error)
	ListUserBranchesForUsers(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error)
	CreateSession(ctx context.Context, p NewSession) (SessionRow, error)
	GetSessionByRefresh(ctx context.Context, refreshHash string) (SessionRow, bool, error)
	RotateSession(ctx context.Context, id uuid.UUID, oldHash, newHash string, expiresAt time.Time) (SessionRow, bool, error)
	// SessionByPrevRefresh finds the live session that REPLACED this refresh hash (token reuse detection).
	SessionByPrevRefresh(ctx context.Context, prevHash string) (SessionRow, bool, error)
	RevokeSessionByID(ctx context.Context, id uuid.UUID) error
	RevokeSession(ctx context.Context, id, userID uuid.UUID) error
	ListSessions(ctx context.Context, userID uuid.UUID) ([]SessionListRow, error) // #4
	RevokeOtherSessions(ctx context.Context, userID, keepID uuid.UUID) error      // #4

	ListRoles(ctx context.Context, businessID uuid.UUID) ([]RoleRow, error)
	CountCustomRoles(ctx context.Context, businessID uuid.UUID) (int64, error)
	GetRole(ctx context.Context, businessID, roleID uuid.UUID) (RoleRow, bool, error)
	UpdateRole(ctx context.Context, businessID, roleID uuid.UUID, name string, perms []string, branchOnly bool, description *string, apps []string) (RoleRow, error)

	ResolveTableToken(ctx context.Context, token string) (TableTokenRow, bool, error)
}

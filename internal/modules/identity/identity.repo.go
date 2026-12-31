package identity

import (
	"context"
	"errors"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// pgRepo is the Postgres-backed identity repository. It wraps the sqlc Queries and a pool handle
// so it can open a transaction. When bound to a tx (via Tx), q runs on the tx, pool is nil, and
// tx holds the live transaction so outbox events can be enqueued in the SAME tx.
type pgRepo struct {
	pool *pgxpool.Pool
	q    *db.Queries
	tx   pgx.Tx // non-nil only inside Tx
}

// NewRepo builds the repo on a connection pool.
func NewRepo(pool *pgxpool.Pool) Repository {
	return &pgRepo{pool: pool, q: db.New(pool)}
}

// Tx runs fn inside a single transaction, passing a repo bound to that tx. Commit on nil error,
// rollback otherwise. Nested Tx (pool==nil) just runs fn on the current tx — signup never nests,
// but this keeps the contract total.
func (r *pgRepo) Tx(ctx context.Context, fn func(Repository) error) error {
	if r.pool == nil {
		return fn(r)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck — rollback after commit is a no-op
	txRepo := &pgRepo{pool: nil, q: r.q.WithTx(tx), tx: tx}
	if err := fn(txRepo); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Enqueue writes an outbox event. Inside Tx it uses the live transaction so the event is durable
// only if the change commits (RFC §4h.i); outside a tx it would have no transaction to bind to and
// is a programming error, so it is guarded.
func (r *pgRepo) Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error {
	if r.tx == nil {
		return errors.New("identity: Enqueue must be called inside Tx")
	}
	return outbox.Enqueue(ctx, r.tx, kind, businessID, branchID, payload)
}

// --- helpers: optional uuid <-> pgtype.UUID ---

func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// --- business + tenancy ---

func (r *pgRepo) CreateBusiness(ctx context.Context, name, slug string, typ *string, tz, currency string) (BusinessRow, error) {
	return r.q.CreateBusiness(ctx, db.CreateBusinessParams{
		Name: name, Slug: slug, Type: typ, Timezone: tz, Currency: currency,
	})
}

func (r *pgRepo) CreateBusinessCopy(ctx context.Context, name, slug string, sourceID uuid.UUID) (BusinessRow, error) {
	return r.q.CreateBusinessCopy(ctx, db.CreateBusinessCopyParams{Name: name, Slug: slug, SourceID: sourceID})
}

func (r *pgRepo) CreateBranch(ctx context.Context, businessID uuid.UUID, name string, state, lga *string, isDefault bool) (BranchRow, error) {
	return r.q.CreateBranch(ctx, db.CreateBranchParams{
		BusinessID: businessID, Name: name, State: state, Lga: lga, IsDefault: isDefault,
	})
}

// GetDefaultBranch returns the business's default ("Main") branch — the one Signup creates with
// is_default=true. Used to default a staff member's home branch when an invite omits one (GAP 12).
func (r *pgRepo) GetDefaultBranch(ctx context.Context, businessID uuid.UUID) (BranchRow, bool, error) {
	row, err := r.q.GetDefaultBranch(ctx, businessID)
	if isNoRows(err) {
		return BranchRow{}, false, nil
	}
	if err != nil {
		return BranchRow{}, false, err
	}
	return row, true, nil
}

// --- roles ---

func (r *pgRepo) CreateRole(ctx context.Context, businessID uuid.UUID, name, kind string, perms []string, branchOnly bool, description *string, apps []string) (RoleRow, error) {
	return r.q.CreateRole(ctx, db.CreateRoleParams{
		BusinessID: businessID, Name: name, Kind: kind, Permissions: perms, BranchOnly: branchOnly, Description: description, Apps: appsOrEmpty(apps),
	})
}

func (r *pgRepo) ListRoles(ctx context.Context, businessID uuid.UUID) ([]RoleRow, error) {
	return r.q.ListRoles(ctx, businessID)
}

func (r *pgRepo) CountCustomRoles(ctx context.Context, businessID uuid.UUID) (int64, error) {
	return r.q.CountCustomRoles(ctx, businessID)
}

func (r *pgRepo) GetRole(ctx context.Context, businessID, roleID uuid.UUID) (RoleRow, bool, error) {
	row, err := r.q.GetRole(ctx, db.GetRoleParams{ID: roleID, BusinessID: businessID})
	if isNoRows(err) {
		return RoleRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) UpdateRole(ctx context.Context, businessID, roleID uuid.UUID, name string, perms []string, branchOnly bool, description *string, apps []string) (RoleRow, error) {
	return r.q.UpdateRole(ctx, db.UpdateRoleParams{
		ID: roleID, BusinessID: businessID, Name: name, Permissions: perms, BranchOnly: branchOnly, Description: description, Apps: appsOrEmpty(apps),
	})
}

func (r *pgRepo) GetRolePerms(ctx context.Context, businessID, roleID uuid.UUID) ([]string, error) {
	row, err := r.q.GetRole(ctx, db.GetRoleParams{ID: roleID, BusinessID: businessID})
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return row.Permissions, nil
}

// --- users ---

func (r *pgRepo) CreateUser(ctx context.Context, p NewUser) (UserRow, error) {
	u, err := r.q.CreateUser(ctx, db.CreateUserParams{
		BusinessID:   p.BusinessID,
		IdentityID:   p.IdentityID,
		Name:         p.Name,
		Email:        p.Email,
		Phone:        p.Phone,
		RoleID:       optUUID(p.RoleID),
		HomeBranchID: optUUID(p.HomeBranchID),
	})
	if err != nil {
		return u, err
	}
	// Cosmos: a membership holds its roles in membership_roles (many per person); keep the row in step with
	// the primary role the user was created with, so the data is consistent from the first moment.
	if p.RoleID != nil {
		if aerr := r.q.AddMembershipRole(ctx, db.AddMembershipRoleParams{UserID: u.ID, RoleID: *p.RoleID}); aerr != nil {
			return u, aerr
		}
	}
	return u, nil
}

func (r *pgRepo) UpdateStaff(ctx context.Context, businessID, userID uuid.UUID, p StaffPatch) (UserRow, bool, error) {
	name := ""
	if p.Name != nil {
		name = *p.Name
	}
	row, err := r.q.UpdateStaff(ctx, db.UpdateStaffParams{
		ID:           userID,
		BusinessID:   businessID,
		Name:         name,
		Phone:        p.Phone,
		RoleID:       optUUID(p.RoleID),
		HomeBranchID: optUUID(p.HomeBranchID),
		Status:       p.Status,
	})
	if isNoRows(err) {
		return UserRow{}, false, nil
	}
	if err != nil {
		return UserRow{}, false, err
	}
	return row, true, nil
}

func (r *pgRepo) DeleteStaff(ctx context.Context, businessID, userID uuid.UUID) (int64, error) {
	return r.q.DeleteStaff(ctx, db.DeleteStaffParams{ID: userID, BusinessID: businessID})
}

func (r *pgRepo) ListUsers(ctx context.Context, businessID uuid.UUID) ([]UserRow, error) {
	return r.q.ListUsers(ctx, businessID)
}

func (r *pgRepo) GetUser(ctx context.Context, businessID, userID uuid.UUID) (UserRow, bool, error) {
	row, err := r.q.GetUser(ctx, db.GetUserParams{ID: userID, BusinessID: businessID})
	if isNoRows(err) {
		return UserRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) GetUserByEmail(ctx context.Context, businessID uuid.UUID, email string) (UserRow, bool, error) {
	row, err := r.q.GetUserByEmail(ctx, db.GetUserByEmailParams{BusinessID: businessID, Lower: email})
	if isNoRows(err) {
		return UserRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) FindUserByEmailAnyBusiness(ctx context.Context, email string) (UserRow, bool, error) {
	row, err := r.q.FindUserByEmailAnyBusiness(ctx, email)
	if isNoRows(err) {
		return UserRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) GetUserByID(ctx context.Context, userID uuid.UUID) (UserRow, bool, error) {
	row, err := r.q.GetUserByID(ctx, userID)
	if isNoRows(err) {
		return UserRow{}, false, nil
	}
	return row, err == nil, err
}

// --- identities (sprint 021) ---

func (r *pgRepo) CreateIdentity(ctx context.Context, email, name string, phone *string) (IdentityRow, error) {
	return r.q.CreateIdentity(ctx, db.CreateIdentityParams{Email: email, Name: name, Phone: phone})
}

func (r *pgRepo) GetIdentity(ctx context.Context, id uuid.UUID) (IdentityRow, bool, error) {
	row, err := r.q.GetIdentity(ctx, id)
	if isNoRows(err) {
		return IdentityRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) FindIdentityByEmail(ctx context.Context, email string) (IdentityRow, bool, error) {
	row, err := r.q.FindIdentityByEmail(ctx, email)
	if isNoRows(err) {
		return IdentityRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) UpdateIdentity(ctx context.Context, id uuid.UUID, name string, phone *string) (IdentityRow, error) {
	return r.q.UpdateIdentity(ctx, db.UpdateIdentityParams{ID: id, Name: name, Phone: phone})
}

// FindOrCreateIdentity: the D13 "invite links an existing identity" primitive. Looks the email up first;
// creates it only if absent. created=true marks a brand-new identity.
func (r *pgRepo) FindOrCreateIdentity(ctx context.Context, email, name string, phone *string) (IdentityRow, bool, error) {
	if row, found, err := r.FindIdentityByEmail(ctx, email); err != nil {
		return IdentityRow{}, false, err
	} else if found {
		return row, false, nil
	}
	row, err := r.CreateIdentity(ctx, email, name, phone)
	return row, err == nil, err
}

func (r *pgRepo) ListMembershipsForIdentity(ctx context.Context, identityID uuid.UUID) ([]MembershipRow, error) {
	return r.q.ListMembershipsForIdentity(ctx, identityID)
}

func (r *pgRepo) FindMembership(ctx context.Context, identityID, businessID uuid.UUID) (UserRow, bool, error) {
	row, err := r.q.FindMembership(ctx, db.FindMembershipParams{IdentityID: identityID, BusinessID: businessID})
	if isNoRows(err) {
		return UserRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) FindMembershipWithRole(ctx context.Context, identityID, businessID, roleID uuid.UUID) (UserRow, bool, error) {
	row, err := r.q.FindMembershipWithRole(ctx, db.FindMembershipWithRoleParams{
		IdentityID: identityID,
		BusinessID: businessID,
		RoleID:     optUUID(&roleID),
	})
	if isNoRows(err) {
		return UserRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) CountMembershipsForIdentity(ctx context.Context, identityID uuid.UUID) (int64, error) {
	return r.q.CountMembershipsForIdentity(ctx, identityID)
}

func (r *pgRepo) UpsertCredentialsByIdentity(ctx context.Context, identityID uuid.UUID, passwordHash, pinHash *string) error {
	_, err := r.q.UpsertCredentialsByIdentity(ctx, db.UpsertCredentialsByIdentityParams{
		IdentityID:   identityID,
		PasswordHash: passwordHash,
		BackupCodes:  []string{},
		PinHash:      pinHash,
	})
	return err
}

func (r *pgRepo) GetCredentialsByIdentity(ctx context.Context, identityID uuid.UUID) (CredentialRow, bool, error) {
	row, err := r.q.GetCredentialsByIdentity(ctx, identityID)
	if isNoRows(err) {
		return CredentialRow{}, false, nil
	}
	return row, err == nil, err
}

// --- onboarding wizard progress (sprint 021 F6) ---

func (r *pgRepo) CreateOnboardingProgress(ctx context.Context, businessID uuid.UUID) error {
	_, err := r.q.CreateOnboardingProgress(ctx, businessID)
	if isNoRows(err) {
		return nil // already existed (ON CONFLICT DO NOTHING) — fine
	}
	return err
}

func (r *pgRepo) GetOnboardingProgress(ctx context.Context, businessID uuid.UUID) (OnboardingProgressRow, bool, error) {
	row, err := r.q.GetOnboardingProgress(ctx, businessID)
	if isNoRows(err) {
		return OnboardingProgressRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) SetOnboardingProgress(ctx context.Context, businessID uuid.UUID, currentStep string, stepsDone []string, completedAt *time.Time) (OnboardingProgressRow, error) {
	return r.q.SetOnboardingProgress(ctx, db.SetOnboardingProgressParams{
		BusinessID:  businessID,
		CurrentStep: currentStep,
		StepsDone:   stepsDone,
		CompletedAt: completedAt,
	})
}

func (r *pgRepo) GetBusiness(ctx context.Context, businessID uuid.UUID) (BusinessRow, bool, error) {
	row, err := r.q.GetBusiness(ctx, businessID)
	if isNoRows(err) {
		return BusinessRow{}, false, nil
	}
	return row, err == nil, err
}

// --- credentials / PIN ---
//
// Sprint 021: credentials belong to the IDENTITY, not the per-business user row. These user_id-keyed
// methods are kept so existing callers (password / 2FA / PIN flows, which hold the authenticated
// userID) need not change — but each resolves userID → identity_id and operates on the identity's
// single credential row. A user whose membership was created identity-first has user_id = NULL on the
// credential row, so keying on user_id directly would miss it; routing through the identity is correct.

// identityOf resolves the identity_id for a user row. Used by the credential shims below.
func (r *pgRepo) identityOf(ctx context.Context, userID uuid.UUID) (uuid.UUID, error) {
	u, err := r.q.GetUserByID(ctx, userID)
	if err != nil {
		return uuid.Nil, err
	}
	return u.IdentityID, nil
}

func (r *pgRepo) UpsertCredentials(ctx context.Context, userID uuid.UUID, passwordHash, pinHash *string) error {
	identityID, err := r.identityOf(ctx, userID)
	if err != nil {
		return err
	}
	return r.UpsertCredentialsByIdentity(ctx, identityID, passwordHash, pinHash)
}

func (r *pgRepo) GetCredentials(ctx context.Context, userID uuid.UUID) (CredentialRow, bool, error) {
	identityID, err := r.identityOf(ctx, userID)
	if err != nil {
		return CredentialRow{}, false, err
	}
	return r.GetCredentialsByIdentity(ctx, identityID)
}

func (r *pgRepo) SetPinHash(ctx context.Context, userID uuid.UUID, pinHash string) error {
	identityID, err := r.identityOf(ctx, userID)
	if err != nil {
		return err
	}
	return r.q.SetPinHashByIdentity(ctx, db.SetPinHashByIdentityParams{IdentityID: identityID, PinHash: &pinHash})
}

func (r *pgRepo) BumpPinFail(ctx context.Context, userID uuid.UUID) (int32, bool, error) {
	identityID, err := r.identityOf(ctx, userID)
	if err != nil {
		return 0, false, err
	}
	row, err := r.q.BumpPinFailByIdentity(ctx, identityID)
	if err != nil {
		return 0, false, err
	}
	return row.PinFails, row.PinLocked, nil
}

func (r *pgRepo) UnlockPin(ctx context.Context, userID uuid.UUID) error {
	identityID, err := r.identityOf(ctx, userID)
	if err != nil {
		return err
	}
	return r.q.UnlockPinByIdentity(ctx, identityID)
}

// --- #1 password ---

func (r *pgRepo) SetPassword(ctx context.Context, userID uuid.UUID, passwordHash string) error {
	identityID, err := r.identityOf(ctx, userID)
	if err != nil {
		return err
	}
	return r.q.SetPasswordByIdentity(ctx, db.SetPasswordByIdentityParams{IdentityID: identityID, PasswordHash: &passwordHash})
}

// --- #2 2FA (TOTP) ---

func (r *pgRepo) StageTotpSecret(ctx context.Context, userID uuid.UUID, secret string) error {
	identityID, err := r.identityOf(ctx, userID)
	if err != nil {
		return err
	}
	return r.q.StageTotpSecretByIdentity(ctx, db.StageTotpSecretByIdentityParams{IdentityID: identityID, TotpSecret: &secret})
}

func (r *pgRepo) EnableTotp(ctx context.Context, userID uuid.UUID, backupCodeHashes []string) error {
	identityID, err := r.identityOf(ctx, userID)
	if err != nil {
		return err
	}
	return r.q.EnableTotpByIdentity(ctx, db.EnableTotpByIdentityParams{IdentityID: identityID, BackupCodes: backupCodeHashes})
}

func (r *pgRepo) SetBackupCodes(ctx context.Context, userID uuid.UUID, backupCodeHashes []string) error {
	identityID, err := r.identityOf(ctx, userID)
	if err != nil {
		return err
	}
	return r.q.SetBackupCodesByIdentity(ctx, db.SetBackupCodesByIdentityParams{IdentityID: identityID, BackupCodes: backupCodeHashes})
}

func (r *pgRepo) DisableTotp(ctx context.Context, userID uuid.UUID) error {
	identityID, err := r.identityOf(ctx, userID)
	if err != nil {
		return err
	}
	return r.q.DisableTotpByIdentity(ctx, identityID)
}

// TouchLastSeen stamps a user's last activity (#8). Best-effort: a failure never blocks a login.
func (r *pgRepo) TouchLastSeen(ctx context.Context, userID uuid.UUID) error {
	return r.q.TouchLastSeen(ctx, userID)
}

// --- staff branch scoping (#11) ---

// uuidStrings renders a uuid slice as text so array params encode under QueryExecModeExec (no
// server type describe); the SQL casts text[] back to uuid[].
func uuidStrings(ids []uuid.UUID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

// CountBranchesInBusiness reports how many of branchIDs belong to businessID — the service uses it
// to reject a cross-tenant or unknown branch before writing the set.
func (r *pgRepo) CountBranchesInBusiness(ctx context.Context, businessID uuid.UUID, branchIDs []uuid.UUID) (int, error) {
	n, err := r.q.CountBranchesInBusiness(ctx, db.CountBranchesInBusinessParams{BusinessID: businessID, BranchIds: uuidStrings(branchIDs)})
	return int(n), err
}

// SetUserBranches replaces a staffer's branch set (clear-then-add). Call it inside a Tx so the
// replacement is atomic.
func (r *pgRepo) SetUserBranches(ctx context.Context, userID uuid.UUID, branchIDs []uuid.UUID) error {
	if err := r.q.ClearUserBranches(ctx, userID); err != nil {
		return err
	}
	for _, b := range branchIDs {
		if err := r.q.AddUserBranch(ctx, db.AddUserBranchParams{UserID: userID, BranchID: b}); err != nil {
			return err
		}
	}
	return nil
}

// ListUserBranches returns one staffer's branch set (branch creation order).
func (r *pgRepo) ListUserBranches(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error) {
	return r.q.ListUserBranches(ctx, userID)
}

// ListUserBranchesForUsers returns (userID → branchIDs) for a set of staffers, grouped per user.
func (r *pgRepo) ListUserBranchesForUsers(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	rows, err := r.q.ListUserBranchesForUsers(ctx, uuidStrings(userIDs))
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID][]uuid.UUID, len(userIDs))
	for _, row := range rows {
		out[row.UserID] = append(out[row.UserID], row.BranchID)
	}
	return out, nil
}

// --- sessions ---

func (r *pgRepo) CreateSession(ctx context.Context, p NewSession) (SessionRow, error) {
	return r.q.CreateSession(ctx, db.CreateSessionParams{
		UserID:      p.UserID,
		BusinessID:  p.BusinessID,
		DeviceLabel: p.DeviceLabel,
		Ip:          p.IP,
		Location:    p.Location,
		RefreshHash: p.RefreshHash,
		ExpiresAt:   p.ExpiresAt,
	})
}

func (r *pgRepo) GetSessionByRefresh(ctx context.Context, refreshHash string) (SessionRow, bool, error) {
	row, err := r.q.GetSessionByRefresh(ctx, refreshHash)
	if isNoRows(err) {
		return SessionRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) RotateSession(ctx context.Context, id uuid.UUID, oldHash, newHash string, expiresAt time.Time) (SessionRow, bool, error) {
	row, err := r.q.RotateSession(ctx, db.RotateSessionParams{ID: id, RefreshHash: newHash, ExpiresAt: expiresAt, OldHash: oldHash})
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionRow{}, false, nil // lost the compare-and-swap: another request already used this token
	}
	return row, err == nil, err
}

func (r *pgRepo) SessionByPrevRefresh(ctx context.Context, prevHash string) (SessionRow, bool, error) {
	row, err := r.q.GetSessionByPrevRefresh(ctx, &prevHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) RevokeSessionByID(ctx context.Context, id uuid.UUID) error {
	return r.q.RevokeSessionByID(ctx, id)
}

func (r *pgRepo) RevokeSession(ctx context.Context, id, userID uuid.UUID) error {
	return r.q.RevokeSession(ctx, db.RevokeSessionParams{ID: id, UserID: userID})
}

// #4: list the user's live (non-revoked) sessions, newest-used first, with device context + the
// user's display name joined (owner gap d).
func (r *pgRepo) ListSessions(ctx context.Context, userID uuid.UUID) ([]SessionListRow, error) {
	return r.q.ListSessions(ctx, userID)
}

// #4: revoke every live session for the user EXCEPT the one given (the current device).
func (r *pgRepo) RevokeOtherSessions(ctx context.Context, userID, keepID uuid.UUID) error {
	return r.q.RevokeOtherSessions(ctx, db.RevokeOtherSessionsParams{UserID: userID, ID: keepID})
}

// --- table tokens (guest scope) ---

func (r *pgRepo) ResolveTableToken(ctx context.Context, token string) (TableTokenRow, bool, error) {
	row, err := r.q.ResolveTableToken(ctx, token)
	if isNoRows(err) {
		return TableTokenRow{}, false, nil
	}
	return row, err == nil, err
}

// HasDisabledMembership reports whether the identity holds a membership the owner has disabled (F-001).
func (r *pgRepo) HasDisabledMembership(ctx context.Context, identityID uuid.UUID) (bool, error) {
	return r.q.IdentityHasDisabledMembership(ctx, identityID)
}

// ---- Cosmos (sprint 022): role sets, per-person extras and removals ----

func (r *pgRepo) MembershipRoleIDs(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error) {
	return r.q.ListMembershipRoleIDs(ctx, userID)
}

func (r *pgRepo) SetMembershipRoles(ctx context.Context, userID uuid.UUID, roleIDs []uuid.UUID) error {
	if err := r.q.ClearMembershipRoles(ctx, userID); err != nil {
		return err
	}
	for _, id := range roleIDs {
		if err := r.q.AddMembershipRole(ctx, db.AddMembershipRoleParams{UserID: userID, RoleID: id}); err != nil {
			return err
		}
	}
	// the primary-role pointer follows the first role (or clears when the person holds none)
	var primary pgtype.UUID
	if len(roleIDs) > 0 {
		primary = pgtype.UUID{Bytes: roleIDs[0], Valid: true}
	}
	return r.q.SetUserPrimaryRole(ctx, db.SetUserPrimaryRoleParams{ID: userID, RoleID: primary})
}

func (r *pgRepo) MembershipGrants(ctx context.Context, userID uuid.UUID) ([]GrantRow, error) {
	return r.q.ListMembershipGrants(ctx, userID)
}

func (r *pgRepo) UpsertMembershipGrant(ctx context.Context, userID uuid.UUID, permission, effect string, grantedBy *uuid.UUID, note *string) error {
	var gb pgtype.UUID
	if grantedBy != nil {
		gb = pgtype.UUID{Bytes: *grantedBy, Valid: true}
	}
	return r.q.UpsertMembershipGrant(ctx, db.UpsertMembershipGrantParams{UserID: userID, Permission: permission, Effect: effect, GrantedBy: gb, Note: note})
}

func (r *pgRepo) DeleteMembershipGrant(ctx context.Context, userID uuid.UUID, permission string) error {
	return r.q.DeleteMembershipGrant(ctx, db.DeleteMembershipGrantParams{UserID: userID, Permission: permission})
}

func (r *pgRepo) SetStatusNote(ctx context.Context, userID uuid.UUID, note *string) error {
	return r.q.SetUserStatusNote(ctx, db.SetUserStatusNoteParams{ID: userID, StatusNote: note})
}

func (r *pgRepo) SetRoleTemplate(ctx context.Context, businessID, roleID uuid.UUID, key string, version int) error {
	v := int32(version)
	return r.q.SetRoleTemplate(ctx, db.SetRoleTemplateParams{ID: roleID, BusinessID: businessID, TemplateKey: &key, TemplateVersion: &v})
}

func (r *pgRepo) LockSeats(ctx context.Context, businessID uuid.UUID) error {
	if r.tx == nil {
		return errors.New("identity: LockSeats must be called inside Tx")
	}
	_, err := r.tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 22))`, businessID.String())
	return err
}

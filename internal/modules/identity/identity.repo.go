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

func (r *pgRepo) CreateBranch(ctx context.Context, businessID uuid.UUID, name string, isDefault bool) (BranchRow, error) {
	return r.q.CreateBranch(ctx, db.CreateBranchParams{
		BusinessID: businessID, Name: name, IsDefault: isDefault,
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

func (r *pgRepo) CreateRole(ctx context.Context, businessID uuid.UUID, name, kind string, perms []string, branchOnly bool, description *string) (RoleRow, error) {
	return r.q.CreateRole(ctx, db.CreateRoleParams{
		BusinessID: businessID, Name: name, Kind: kind, Permissions: perms, BranchOnly: branchOnly, Description: description,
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

func (r *pgRepo) UpdateRole(ctx context.Context, businessID, roleID uuid.UUID, name string, perms []string, branchOnly bool, description *string) (RoleRow, error) {
	return r.q.UpdateRole(ctx, db.UpdateRoleParams{
		ID: roleID, BusinessID: businessID, Name: name, Permissions: perms, BranchOnly: branchOnly, Description: description,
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
	return r.q.CreateUser(ctx, db.CreateUserParams{
		BusinessID:   p.BusinessID,
		Name:         p.Name,
		Email:        p.Email,
		Phone:        p.Phone,
		RoleID:       optUUID(p.RoleID),
		HomeBranchID: optUUID(p.HomeBranchID),
	})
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

// --- credentials / PIN ---

func (r *pgRepo) UpsertCredentials(ctx context.Context, userID uuid.UUID, passwordHash, pinHash *string) error {
	_, err := r.q.UpsertCredentials(ctx, db.UpsertCredentialsParams{
		UserID:       userID,
		PasswordHash: passwordHash,
		PinHash:      pinHash,
		BackupCodes:  []string{},
	})
	return err
}

func (r *pgRepo) GetCredentials(ctx context.Context, userID uuid.UUID) (CredentialRow, bool, error) {
	row, err := r.q.GetCredentials(ctx, userID)
	if isNoRows(err) {
		return CredentialRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) SetPinHash(ctx context.Context, userID uuid.UUID, pinHash string) error {
	return r.q.SetPinHash(ctx, db.SetPinHashParams{UserID: userID, PinHash: &pinHash})
}

func (r *pgRepo) BumpPinFail(ctx context.Context, userID uuid.UUID) (int32, bool, error) {
	row, err := r.q.BumpPinFail(ctx, userID)
	if err != nil {
		return 0, false, err
	}
	return row.PinFails, row.PinLocked, nil
}

func (r *pgRepo) UnlockPin(ctx context.Context, userID uuid.UUID) error {
	return r.q.UnlockPin(ctx, userID)
}

// --- sessions ---

func (r *pgRepo) CreateSession(ctx context.Context, p NewSession) (SessionRow, error) {
	return r.q.CreateSession(ctx, db.CreateSessionParams{
		UserID:      p.UserID,
		BusinessID:  p.BusinessID,
		DeviceLabel: p.DeviceLabel,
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

func (r *pgRepo) RotateSession(ctx context.Context, id uuid.UUID, newHash string, expiresAt time.Time) (SessionRow, error) {
	return r.q.RotateSession(ctx, db.RotateSessionParams{ID: id, RefreshHash: newHash, ExpiresAt: expiresAt})
}

func (r *pgRepo) RevokeSession(ctx context.Context, id, userID uuid.UUID) error {
	return r.q.RevokeSession(ctx, db.RevokeSessionParams{ID: id, UserID: userID})
}

// --- table tokens (guest scope) ---

func (r *pgRepo) ResolveTableToken(ctx context.Context, token string) (TableTokenRow, bool, error) {
	row, err := r.q.ResolveTableToken(ctx, token)
	if isNoRows(err) {
		return TableTokenRow{}, false, nil
	}
	return row, err == nil, err
}

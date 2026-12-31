package admin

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
	q *db.Queries
}

// NewRepo builds the Postgres-backed admin repository.
func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{q: db.New(pool)} }

func (r *pgRepo) GetAdminByEmail(ctx context.Context, email string) (db.AdminUser, bool, error) {
	a, err := r.q.GetAdminUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AdminUser{}, false, nil
	}
	if err != nil {
		return db.AdminUser{}, false, err
	}
	return a, true, nil
}

func (r *pgRepo) GetAdmin(ctx context.Context, id uuid.UUID) (db.AdminUser, bool, error) {
	a, err := r.q.GetAdminUser(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AdminUser{}, false, nil
	}
	if err != nil {
		return db.AdminUser{}, false, err
	}
	return a, true, nil
}

func (r *pgRepo) UpsertBootstrap(ctx context.Context, email, name string) (db.AdminUser, error) {
	return r.q.UpsertBootstrapAdmin(ctx, db.UpsertBootstrapAdminParams{Email: email, Name: name})
}

func (r *pgRepo) CreateAdmin(ctx context.Context, p db.CreateAdminUserParams) (db.AdminUser, error) {
	return r.q.CreateAdminUser(ctx, p)
}

func (r *pgRepo) SetRole(ctx context.Context, id uuid.UUID, role string) error {
	return r.q.SetAdminRole(ctx, db.SetAdminRoleParams{ID: id, Role: role})
}

func (r *pgRepo) SetActive(ctx context.Context, id uuid.UUID, active bool) error {
	return r.q.SetAdminActive(ctx, db.SetAdminActiveParams{ID: id, Active: active})
}

func (r *pgRepo) TouchSeen(ctx context.Context, id uuid.UUID) error {
	return r.q.TouchAdminSeen(ctx, id)
}

func (r *pgRepo) ListAdmins(ctx context.Context) ([]db.AdminUser, error) {
	return r.q.ListAdminUsers(ctx)
}

func (r *pgRepo) ListBusinesses(ctx context.Context, p db.AdminListBusinessesParams) ([]db.AdminListBusinessesRow, error) {
	return r.q.AdminListBusinesses(ctx, p)
}

func (r *pgRepo) CountBusinesses(ctx context.Context, search, status *string) (int64, error) {
	return r.q.AdminCountBusinesses(ctx, db.AdminCountBusinessesParams{Search: search, Status: status})
}

func (r *pgRepo) BusinessDetail(ctx context.Context, id uuid.UUID) (db.AdminBusinessDetailRow, bool, error) {
	row, err := r.q.AdminBusinessDetail(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AdminBusinessDetailRow{}, false, nil
	}
	if err != nil {
		return db.AdminBusinessDetailRow{}, false, err
	}
	return row, true, nil
}

func (r *pgRepo) Suspend(ctx context.Context, id uuid.UUID, reason string, by uuid.UUID) error {
	return r.q.SuspendBusiness(ctx, db.SuspendBusinessParams{
		ID:          id,
		Reason:      &reason,
		SuspendedBy: pgUUID(by),
	})
}

func (r *pgRepo) RevokeBusinessSessions(ctx context.Context, businessID uuid.UUID) error {
	return r.q.RevokeBusinessSessions(ctx, businessID)
}

func (r *pgRepo) Reactivate(ctx context.Context, id uuid.UUID) error {
	return r.q.ReactivateBusiness(ctx, id)
}

func (r *pgRepo) PlatformCounts(ctx context.Context) (db.AdminPlatformCountsRow, error) {
	return r.q.AdminPlatformCounts(ctx)
}

func pgUUID(id uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: id != uuid.Nil}
}

func (r *pgRepo) ListOperatorRoles(ctx context.Context) ([]db.OperatorRole, error) {
	return r.q.ListOperatorRoles(ctx)
}

func (r *pgRepo) GetOperatorRole(ctx context.Context, key string) (db.OperatorRole, bool, error) {
	row, err := r.q.GetOperatorRole(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.OperatorRole{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) UpsertOperatorRole(ctx context.Context, p db.UpsertOperatorRoleParams) (db.OperatorRole, error) {
	return r.q.UpsertOperatorRole(ctx, p)
}

func (r *pgRepo) InsertOperatorRoleIfMissing(ctx context.Context, key, name string, perms []string, version int) error {
	return r.q.InsertOperatorRoleIfMissing(ctx, db.InsertOperatorRoleIfMissingParams{Key: key, Name: name, Permissions: perms, TemplateVersion: ptrInt32(version)})
}

func ptrInt32(v int) *int32 { x := int32(v); return &x }

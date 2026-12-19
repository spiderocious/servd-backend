package business

import (
	"context"
	"errors"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// pgRepo is the Postgres-backed business repository (sqlc Queries). Read-mostly; the heavy
// transactional work (provisioning a business) lives in the identity module's signup.
type pgRepo struct {
	q *db.Queries
}

// NewRepo builds the repo on a connection pool.
func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{q: db.New(pool)} }

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// --- business profile ---

func (r *pgRepo) GetBusiness(ctx context.Context, id uuid.UUID) (BusinessRow, bool, error) {
	row, err := r.q.GetBusiness(ctx, id)
	if isNoRows(err) {
		return BusinessRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) UpdateProfile(ctx context.Context, id uuid.UUID, name string, typ, cuisine *string, tz string, in ProfileInput) (BusinessRow, error) {
	return r.q.UpdateBusinessProfile(ctx, db.UpdateBusinessProfileParams{
		ID: id, Name: name, Type: typ, Cuisine: cuisine, Timezone: tz,
		LegalName: in.LegalName, Email: in.Email, Phone: in.Phone,
		CacNumber: in.CACNumber, TaxID: in.TaxID, LogoUrl: in.LogoURL,
	})
}

// SoftDelete marks the business 'deleted' (owner gap c). Returns rows affected: 0 means it was
// already deleted. No purge.
func (r *pgRepo) SoftDelete(ctx context.Context, id uuid.UUID, reason *string) (int64, error) {
	return r.q.SoftDeleteBusiness(ctx, db.SoftDeleteBusinessParams{ID: id, Reason: reason})
}

// RevokeBusinessSessions revokes every live refresh session of the business so a soft-delete bites
// immediately (the owner can't keep minting access tokens through the refresh window). Reuses the
// same query admin suspend uses.
func (r *pgRepo) RevokeBusinessSessions(ctx context.Context, id uuid.UUID) error {
	return r.q.RevokeBusinessSessions(ctx, id)
}

// --- branches ---

func (r *pgRepo) ListBranches(ctx context.Context, businessID uuid.UUID) ([]BranchRow, error) {
	return r.q.ListBranches(ctx, businessID)
}

func (r *pgRepo) GetBranch(ctx context.Context, businessID, branchID uuid.UUID) (BranchRow, bool, error) {
	row, err := r.q.GetBranch(ctx, db.GetBranchParams{ID: branchID, BusinessID: businessID})
	if isNoRows(err) {
		return BranchRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) CreateBranch(ctx context.Context, businessID uuid.UUID, in BranchInput, isDefault bool) (BranchRow, error) {
	return r.q.CreateBranch(ctx, db.CreateBranchParams{
		BusinessID: businessID, Name: in.Name, Address: in.Address, State: in.State, Lga: in.LGA, IsDefault: isDefault,
	})
}

func (r *pgRepo) UpdateBranch(ctx context.Context, businessID, branchID uuid.UUID, in BranchInput) (BranchRow, error) {
	return r.q.UpdateBranch(ctx, db.UpdateBranchParams{
		ID: branchID, BusinessID: businessID, Name: in.Name, Address: in.Address, State: in.State, Lga: in.LGA,
	})
}

// --- areas ---

func (r *pgRepo) ListAreas(ctx context.Context, branchID uuid.UUID) ([]AreaRow, error) {
	return r.q.ListAreas(ctx, branchID)
}

func (r *pgRepo) GetArea(ctx context.Context, businessID, areaID uuid.UUID) (AreaRow, bool, error) {
	row, err := r.q.GetArea(ctx, db.GetAreaParams{ID: areaID, BusinessID: businessID})
	if isNoRows(err) {
		return AreaRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) CreateArea(ctx context.Context, businessID, branchID uuid.UUID, name string, sort int32) (AreaRow, error) {
	return r.q.CreateArea(ctx, db.CreateAreaParams{BusinessID: businessID, BranchID: branchID, Name: name, SortOrder: sort})
}

// --- devices ---

func (r *pgRepo) ListDevices(ctx context.Context, branchID uuid.UUID) ([]DeviceRow, error) {
	return r.q.ListDevices(ctx, branchID)
}

func (r *pgRepo) GetDevice(ctx context.Context, businessID, deviceID uuid.UUID) (DeviceRow, bool, error) {
	row, err := r.q.GetDevice(ctx, db.GetDeviceParams{ID: deviceID, BusinessID: businessID})
	if isNoRows(err) {
		return DeviceRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) CreateDevice(ctx context.Context, businessID, branchID uuid.UUID, kind, label string) (DeviceRow, error) {
	return r.q.CreateDevice(ctx, db.CreateDeviceParams{BusinessID: businessID, BranchID: branchID, Kind: kind, Label: label})
}

func (r *pgRepo) SetDeviceLocked(ctx context.Context, deviceID uuid.UUID, locked bool) error {
	return r.q.SetDeviceLocked(ctx, db.SetDeviceLockedParams{ID: deviceID, Locked: locked})
}

// --- settings ---

func (r *pgRepo) GetSettings(ctx context.Context, businessID uuid.UUID) (SettingsRow, bool, error) {
	row, err := r.q.GetBusinessSettings(ctx, businessID)
	if isNoRows(err) {
		return SettingsRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) UpsertSettings(ctx context.Context, businessID uuid.UUID, settingsJSON string) (SettingsRow, error) {
	return r.q.UpsertBusinessSettings(ctx, db.UpsertBusinessSettingsParams{BusinessID: businessID, Settings: settingsJSON})
}

// --- onboarding (#28) ---

// GetOnboarding returns the dismissed flag; ok=false when no row exists yet (⇒ not dismissed).
func (r *pgRepo) GetOnboarding(ctx context.Context, businessID uuid.UUID) (OnboardingRow, bool, error) {
	row, err := r.q.GetOnboarding(ctx, businessID)
	if isNoRows(err) {
		return OnboardingRow{}, false, nil
	}
	return row, err == nil, err
}

// DismissOnboarding marks the setup card dismissed (upsert, lazy-creates the row).
func (r *pgRepo) DismissOnboarding(ctx context.Context, businessID uuid.UUID) (OnboardingRow, error) {
	return r.q.DismissOnboarding(ctx, businessID)
}

// SetupCounts returns the live counts that derive the menu/tables/staff step completion.
func (r *pgRepo) SetupCounts(ctx context.Context, businessID uuid.UUID) (menuGroups, tables, staff int64, err error) {
	if menuGroups, err = r.q.CountMenuGroups(ctx, businessID); err != nil {
		return
	}
	if tables, err = r.q.CountTables(ctx, businessID); err != nil {
		return
	}
	staff, err = r.q.CountStaff(ctx, businessID)
	return
}

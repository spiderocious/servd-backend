package business

import (
	"context"

	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// Service is the business module's cross-module seam (RFC §9c). Other modules (menu, order, call)
// resolve a branch/area to confirm it belongs to the tenant before acting on it.
type Service interface {
	// BranchExists reports whether a branch belongs to a business (tenant guard for other modules).
	BranchExists(ctx context.Context, businessID, branchID uuid.UUID) (bool, error)
	// GetBusiness loads the business profile (used for currency/timezone by pricing + reports).
	GetBusiness(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BusinessView]
	// Preferences exposes the typed behavioural preferences (#30) to other modules — order placement
	// (auto-accept), guest flows (tipping/prep/sold-out) and reports (target prep time). Always
	// complete (defaults when unsaved).
	Preferences(ctx context.Context, businessID uuid.UUID) (BehaviourPrefs, error)
}

// Repository is the Postgres persistence seam for the business module.
type Repository interface {
	GetBusiness(ctx context.Context, id uuid.UUID) (BusinessRow, bool, error)
	UpdateProfile(ctx context.Context, id uuid.UUID, name string, typ, cuisine *string, tz string, in ProfileInput) (BusinessRow, error)
	SoftDelete(ctx context.Context, id uuid.UUID, reason *string) (int64, error) // owner gap c
	RevokeBusinessSessions(ctx context.Context, id uuid.UUID) error              // owner gap c

	ListBranches(ctx context.Context, businessID uuid.UUID) ([]BranchRow, error)
	GetBranch(ctx context.Context, businessID, branchID uuid.UUID) (BranchRow, bool, error)
	CreateBranch(ctx context.Context, businessID uuid.UUID, in BranchInput, isDefault bool) (BranchRow, error)
	UpdateBranch(ctx context.Context, businessID, branchID uuid.UUID, in BranchInput) (BranchRow, error)

	ListAreas(ctx context.Context, branchID uuid.UUID) ([]AreaRow, error)
	GetArea(ctx context.Context, businessID, areaID uuid.UUID) (AreaRow, bool, error)
	CreateArea(ctx context.Context, businessID, branchID uuid.UUID, name string, sort int32) (AreaRow, error)

	ListDevices(ctx context.Context, branchID uuid.UUID) ([]DeviceRow, error)
	GetDevice(ctx context.Context, businessID, deviceID uuid.UUID) (DeviceRow, bool, error)
	CreateDevice(ctx context.Context, businessID, branchID uuid.UUID, kind, label string) (DeviceRow, error)
	SetDeviceLocked(ctx context.Context, deviceID uuid.UUID, locked bool) error

	GetSettings(ctx context.Context, businessID uuid.UUID) (SettingsRow, bool, error)
	UpsertSettings(ctx context.Context, businessID uuid.UUID, settingsJSON string) (SettingsRow, error)

	// onboarding (#28)
	GetOnboarding(ctx context.Context, businessID uuid.UUID) (OnboardingRow, bool, error)
	DismissOnboarding(ctx context.Context, businessID uuid.UUID) (OnboardingRow, error)
	SetupCounts(ctx context.Context, businessID uuid.UUID) (menuGroups, tables, staff int64, err error)
}

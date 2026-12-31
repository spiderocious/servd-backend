package admin

import (
	"context"
	"servd/backend/internal/platform/otpdelivery"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// Repository is the Postgres seam for admin principals + the businesses console. Admin writes that
// also move money or state elsewhere go through the reused domain services (MoneyOps), never here.
type Repository interface {
	GetAdminByEmail(ctx context.Context, email string) (db.AdminUser, bool, error)
	GetAdmin(ctx context.Context, id uuid.UUID) (db.AdminUser, bool, error)
	UpsertBootstrap(ctx context.Context, email, name string) (db.AdminUser, error)
	CreateAdmin(ctx context.Context, p db.CreateAdminUserParams) (db.AdminUser, error)
	SetRole(ctx context.Context, id uuid.UUID, role string) error
	SetActive(ctx context.Context, id uuid.UUID, active bool) error
	TouchSeen(ctx context.Context, id uuid.UUID) error
	ListAdmins(ctx context.Context) ([]db.AdminUser, error)
	ListOperatorRoles(ctx context.Context) ([]db.OperatorRole, error)
	GetOperatorRole(ctx context.Context, key string) (db.OperatorRole, bool, error)
	UpsertOperatorRole(ctx context.Context, p db.UpsertOperatorRoleParams) (db.OperatorRole, error)
	InsertOperatorRoleIfMissing(ctx context.Context, key, name string, perms []string, version int) error

	ListBusinesses(ctx context.Context, p db.AdminListBusinessesParams) ([]db.AdminListBusinessesRow, error)
	CountBusinesses(ctx context.Context, search, status *string) (int64, error)
	BusinessDetail(ctx context.Context, id uuid.UUID) (db.AdminBusinessDetailRow, bool, error)
	Suspend(ctx context.Context, id uuid.UUID, reason string, by uuid.UUID) error
	// RevokeBusinessSessions revokes every live refresh session of a business, called on suspend so a
	// suspended tenant can't renew access for 30 days (BUG-08).
	RevokeBusinessSessions(ctx context.Context, businessID uuid.UUID) error
	Reactivate(ctx context.Context, id uuid.UUID) error
	PlatformCounts(ctx context.Context) (db.AdminPlatformCountsRow, error)
}

// Tokens mints an aud:admin access token for a signed-in operator. Backed by auth.Issuer; the admin
// module never touches the signing secret.
type Tokens interface {
	MintAdmin(adminID uuid.UUID, role string, perms []string) (token string, expiresAtUnix int64, err error)
}

// Challenge is the OTP seam (reuses auth.OTPStore). Issue returns the code for the sender; Verify
// consumes it. Errors map to distinct admin codes in the service.
type Challenge interface {
	Issue(ctx context.Context, id string) (code string, err error)
	Verify(ctx context.Context, id, code string) error
}

// Sender delivers the login code (reuses the active email provider). Best-effort.
type Sender interface {
	SendOTP(ctx context.Context, email, code string) error
}

// OTPQueue schedules asynchronous OTP delivery (outbox → worker, with retry). Optional: when set the
// login path enqueues instead of calling Sender inline.
type OTPQueue interface {
	Enqueue(ctx context.Context, id, to string, purpose otpdelivery.Purpose) error
}

// Providers is the provider-switching seam (RFC §7c) over the global registry.
type Providers interface {
	Capabilities() []string
	RegisteredNames(capability string) []string
	Active(ctx context.Context, capability string) string
	Switch(ctx context.Context, capability, name string, updatedBy *uuid.UUID) error
}

// Flags is the runtime config seam (RFC §7b). A small, explicit allow-list of operator-settable
// keys lives in the service; this just reads/writes raw global values.
type Flags interface {
	GetGlobalString(ctx context.Context, key, def string) string
	SetGlobal(ctx context.Context, key string, value any, updatedBy *uuid.UUID) error
}

// MoneyOps reuses the payment + payout domain services so admin money actions go through the SAME
// ledger-safe paths as the owner's (RFC §7d.iii). Admin never posts to the ledger directly.
type MoneyOps interface {
	// Refund issues (or part-issues) a refund for a payment the admin names by business + id.
	Refund(ctx context.Context, businessID, paymentID uuid.UUID, amount money.Money, reason string) error
	// RetryPayout re-queues a failed payout for the worker to execute again.
	RetryPayout(ctx context.Context, businessID, payoutID uuid.UUID) error
}

// AuditLog is the read+write audit seam (platform lib).
type AuditLog interface {
	Write(ctx context.Context, e audit.Event) error
	List(ctx context.Context, q audit.Query) ([]audit.Event, error)
}

// controllerService is the admin-console surface the controller depends on.
type controllerService interface {
	// operator roles (sprint 022)
	ListRoles(ctx context.Context) httpx.ServiceResult[[]OperatorRoleView]
	CreateRole(ctx context.Context, in OperatorRoleInput) httpx.ServiceResult[OperatorRoleView]
	UpdateRole(ctx context.Context, key string, in OperatorRoleInput) httpx.ServiceResult[OperatorRoleView]
	ResetRole(ctx context.Context, key string, actor *Principal) httpx.ServiceResult[OperatorRoleView]

	// auth
	RequestOTP(ctx context.Context, req LoginStartReq) httpx.ServiceResult[struct{}]
	VerifyOTP(ctx context.Context, req LoginVerifyReq) httpx.ServiceResult[SessionView]
	Me(ctx context.Context, p Principal) httpx.ServiceResult[AdminView]

	// config / providers
	ListConfig(ctx context.Context) httpx.ServiceResult[[]FlagView]
	SetConfig(ctx context.Context, p Principal, req SetFlagReq) httpx.ServiceResult[FlagView]
	ListProviders(ctx context.Context) httpx.ServiceResult[[]ProviderView]
	SwitchProvider(ctx context.Context, p Principal, req SwitchProviderReq) httpx.ServiceResult[ProviderView]

	// businesses
	ListBusinesses(ctx context.Context, req ListBusinessesQuery) httpx.ServiceResult[BusinessPage]
	GetBusiness(ctx context.Context, id uuid.UUID) httpx.ServiceResult[BusinessDetailView]
	SuspendBusiness(ctx context.Context, p Principal, id uuid.UUID, req SuspendReq) httpx.ServiceResult[BusinessDetailView]
	ReactivateBusiness(ctx context.Context, p Principal, id uuid.UUID) httpx.ServiceResult[BusinessDetailView]

	// money ops
	IssueRefund(ctx context.Context, p Principal, req AdminRefundReq) httpx.ServiceResult[struct{}]
	RetryPayout(ctx context.Context, p Principal, req AdminPayoutRetryReq) httpx.ServiceResult[struct{}]

	// dashboards / trace / audit
	Dashboard(ctx context.Context) httpx.ServiceResult[DashboardView]
	ListCodes(ctx context.Context) httpx.ServiceResult[[]CodeView]
	TraceCode(ctx context.Context, identity string) httpx.ServiceResult[CodeView]
	ListAudit(ctx context.Context, req AuditQuery) httpx.ServiceResult[[]AuditView]

	// operators
	ListAdmins(ctx context.Context) httpx.ServiceResult[[]AdminView]
	CreateAdmin(ctx context.Context, p Principal, req CreateAdminReq) httpx.ServiceResult[AdminView]
	UpdateAdmin(ctx context.Context, p Principal, id uuid.UUID, req UpdateAdminReq) httpx.ServiceResult[AdminView]
}

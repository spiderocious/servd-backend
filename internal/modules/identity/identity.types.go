package identity

import (
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/auth"

	"github.com/google/uuid"
)

// PermissionItem is a catalogue entry for the owner roles UI: the stable key plus a human label.
type PermissionItem struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// permissionCatalogue is the full 14-permission catalogue with display labels (RFC §3d.v). The
// keys are the contract (auth.Perm*); labels are presentational.
func permissionCatalogue() []PermissionItem {
	return []PermissionItem{
		{auth.PermTakeOrders, "Take orders"},
		{auth.PermTableCalls, "Answer table calls"},
		{auth.PermMarkServed, "Mark items served"},
		{auth.PermEditOrders, "Edit orders"},
		{auth.PermCancelOrders, "Cancel orders"},
		{auth.PermCollectPayments, "Collect payments"},
		{auth.PermPrintBills, "Print bills"},
		{auth.PermIssueRefunds, "Issue refunds"},
		{auth.PermSoldOut, "Mark items sold out"},
		{auth.PermEditMenus, "Edit menus"},
		{auth.PermManageTables, "Manage tables"},
		{auth.PermViewReports, "View reports"},
		{auth.PermManageStaff, "Manage staff"},
		{auth.PermManageBranches, "Manage branches"},
	}
}

// --- wire requests ---

// SignupInput provisions a new Business + owner (RFC §5f). OTP must already be verified.
type SignupInput struct {
	BusinessName string `json:"businessName"`
	OwnerName    string `json:"ownerName"`
	Email        string `json:"email"`
	Phone        string `json:"phone"`
	Type         string `json:"type"` // restaurant type (ref data)
}

type OTPRequestInput struct {
	Channel string `json:"channel"` // "email" | "sms" | "whatsapp"
	Address string `json:"address"` // email or phone
}

// ChallengeView is the descriptor returned when a login/signup intent initiates a credential step
// (auth-method-negotiation design). Today the only challenge is "otp" over "email"; the shape is
// built so future methods (password, passkey, totp, or "none" for a trusted device) slot in without
// changing the client's control flow — it renders whatever challenge comes back and submits the
// proof to the same intent endpoint. Deliberately carries NO account-existence signal: a login
// initiate for a known vs unknown email returns a byte-identical ChallengeView (no enumeration).
type ChallengeView struct {
	Challenge string `json:"challenge"` // "otp" (future: "password" | "passkey" | "totp" | "none")
	Channel   string `json:"channel"`   // "email" (future: "sms" | "whatsapp")
	ExpiresIn int    `json:"expiresInSeconds"`
}

type OTPVerifyInput struct {
	Address string `json:"address"`
	Code    string `json:"code"`
}

type PinInput struct {
	UserID string `json:"userId"`
	PIN    string `json:"pin"`
}

// --- #1 change password ---

// ChangePasswordInput is POST /owner/account/password. `current` is required ONLY when the account
// already has a password set (OTP-only accounts set their first password with no current); the
// service enforces that. `next` must meet the minimum length.
type ChangePasswordInput struct {
	Current string `json:"current"`
	Next    string `json:"next"`
}

// --- #2 two-step verification (TOTP) ---

// TotpEnrolView is returned by POST /owner/account/2fa/totp/enrol: the staged (not-yet-active) secret
// and a provisioning URI the client renders as a QR for an authenticator app. 2FA is NOT on until
// the user verifies a code (POST …/verify). The secret is also returned as text for manual entry.
type TotpEnrolView struct {
	Secret          string `json:"secret"`          // base32, for manual entry
	ProvisioningURI string `json:"provisioningUri"` // otpauth://… — render as QR
}

// TotpVerifyInput proves possession of the authenticator during enrolment (activates 2FA) — the code
// is the 6-digit TOTP.
type TotpVerifyInput struct {
	Code string `json:"code"`
}

// TotpEnabledView is returned once 2FA is activated: the one-time backup codes, shown ONCE (only
// their hashes are stored). The client must tell the user to save them now.
type TotpEnabledView struct {
	BackupCodes []string `json:"backupCodes"`
}

// TwoFactorStatusView reports whether 2FA is currently active + how many backup codes remain.
type TwoFactorStatusView struct {
	Enabled          bool `json:"enabled"`
	BackupCodesLeft  int  `json:"backupCodesLeft"`
}

// --- #4 signed-in devices / sessions ---

// SessionView is one of the user's live sessions for the "signed-in devices" list.
type SessionView struct {
	ID          string    `json:"id"`
	DeviceLabel *string   `json:"deviceLabel"` // "MacBook Pro · Chrome"; null if the UA was unparseable
	Location    *string   `json:"location"`    // "Lagos, NG"; null when geo is unconfigured/unresolved
	UserName    string    `json:"userName"`    // the acting user's display name (owner gap d)
	Current     bool      `json:"current"`     // true for the session making this request
	CreatedAt   time.Time `json:"createdAt"`
	LastUsedAt  time.Time `json:"lastUsedAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

type RoleInput struct {
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
	BranchOnly  bool     `json:"branchOnly"`
	// Description is the optional "Description (optional)" field on the New/Edit-role screen (#10).
	// Blank ⇒ cleared. Only meaningful for custom roles; built-ins ignore it.
	Description *string `json:"description"`
}

type StaffInput struct {
	Name         string `json:"name"`
	Email        string `json:"email"`
	Phone        string `json:"phone"`
	RoleID       string `json:"roleId"`
	HomeBranchID string `json:"homeBranchId"`
	// BranchIDs (#11) is the invite's "Branches" multi-select: the full set of branches this staffer
	// may see. Empty ⇒ default to the home branch alone. The home branch is always folded in so a
	// staffer can never be scoped away from their own primary branch.
	BranchIDs []string `json:"branchIds"`
	PIN       string   `json:"pin"` // optional, for passcode-only staff
}

// StaffUpdateInput is the PATCH /owner/staff/:id body (GAP 12): reassign a staff member's role or
// home branch, or fix their name/phone. Every field is a pointer so an omitted field is left
// unchanged (JSON null and absent both decode to nil here); only fields the caller sends are
// applied. Email is not updatable (identity is keyed on it).
type StaffUpdateInput struct {
	Name         *string `json:"name"`
	Phone        *string `json:"phone"`
	RoleID       *string `json:"roleId"`
	HomeBranchID *string `json:"homeBranchId"`
	// BranchIDs (#11) replaces the staffer's branch visibility set when sent. nil ⇒ set unchanged; a
	// present (possibly empty) slice ⇒ replace. The (new or existing) home branch is always folded in.
	BranchIDs *[]string `json:"branchIds"`
	// Active toggles the member's access (#7): true ⇒ status "active", false ⇒ "disabled". A disabled
	// staff member keeps their row/role but can't authenticate. nil ⇒ status unchanged.
	Active *bool `json:"active"`
}

// StaffPatch is the resolved, repo-facing form of a staff update: strings parsed to typed ids, nil
// meaning "leave unchanged".
type StaffPatch struct {
	Name         *string
	Phone        *string
	RoleID       *uuid.UUID
	HomeBranchID *uuid.UUID
	// Status is the resolved users.status value ("active"|"disabled"); nil ⇒ unchanged.
	Status *string
}

// --- cross-app login handoff (sprint 011) ---

// AuthorizeInput is POST /auth/authorize: mint a one-time cross-app login code. The caller
// (accounts.) has the user's verified OTP; `target` is the destination APP SLUG (owner|kitchen|
// waiter|admin) and `redirectUri` is that app's /auth/callback. Device.IP is derived server-side
// (same client-IP rule as login) and binds the minted code to the issuing IP — never read from body.
type AuthorizeInput struct {
	Email       string     `json:"email"`
	Code        string     `json:"code"` // the OTP, same credential /auth/login verify takes
	Target      string     `json:"target"`
	RedirectURI string     `json:"redirectUri"`
	Device      DeviceInfo `json:"-"`
}

// AuthorizeView is the authorize success body: the opaque one-time code plus the (validated) redirect
// the caller should send the browser to (echoed back so the FE has a single source for the next hop).
type AuthorizeView struct {
	Code        string `json:"code"`
	RedirectURI string `json:"redirectUri"`
}

// ExchangeInput is POST /auth/exchange: trade a one-time code for the real token pair. `App` is the
// exchanging app's slug (from the X-Servd-App header) and Device.IP is the exchanging client's IP —
// both server-derived at the controller, never from the JSON body (which carries only `code`).
type ExchangeInput struct {
	Code   string     `json:"code"`
	App    string     `json:"-"` // X-Servd-App slug (owner|kitchen|waiter|admin)
	Device DeviceInfo `json:"-"`
}

// --- wire responses ---

// TokenView is the auth response the client stores.
type TokenView struct {
	Tokens  auth.TokenPair `json:"tokens"`
	User    UserView       `json:"user"`
}

// UserView is the safe projection of a user (no credential material).
type UserView struct {
	ID           string    `json:"id"`
	BusinessID   string    `json:"businessId"`
	Name         string    `json:"name"`
	Email        *string   `json:"email"`
	Phone        *string   `json:"phone"`
	Status       string    `json:"status"`
	RoleID       *string   `json:"roleId"`
	RoleName     string    `json:"roleName"` // role's display name ("Owner"/"Manager"/"Kitchen"/…); "" if unassigned
	Permissions  []string  `json:"permissions"`
	HomeBranchID *string   `json:"homeBranchId"`
	BranchIDs    []string  `json:"branchIds"` // #11: full branch visibility set; empty = all branches
	LastSeenAt   *string   `json:"lastSeenAt"` // #8: last sign-in/activity; null for a never-signed-in (invited) staffer
	CreatedAt    time.Time `json:"createdAt"`
}

type RoleView struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Permissions []string `json:"permissions"`
	BranchOnly  bool     `json:"branchOnly"`
	Description *string  `json:"description"` // #10
}

type OTPChallengeView struct {
	Address   string `json:"address"`
	ExpiresIn int    `json:"expiresInSeconds"`
}

// GuestScope is what a table token resolves to (RFC §5a.i) — a guest's whole identity.
type GuestScope struct {
	BusinessID uuid.UUID
	BranchID   uuid.UUID
	TableID    uuid.UUID
	Token      string
}

// --- row types: thin aliases over the sqlc-generated rows ---
// The repo returns generated structs directly; these aliases keep the Repository interface and
// the service free of the generated package name while staying a zero-cost mapping.

type (
	BusinessRow   = db.Business
	BranchRow     = db.Branch
	RoleRow       = db.Role
	UserRow       = db.User
	CredentialRow = db.Credential
	SessionRow    = db.Session
	SessionListRow = db.ListSessionsRow // sessions + user_name join for the signed-in-devices list
	TableTokenRow = db.TableToken
)

// NewUser is the input for creating a user row (owner or staff). RoleID/HomeBranchID are optional.
type NewUser struct {
	BusinessID   uuid.UUID
	Name         string
	Email        *string
	Phone        *string
	RoleID       *uuid.UUID
	HomeBranchID *uuid.UUID
}

// NewSession is the input for creating a refresh session row.
type NewSession struct {
	UserID      uuid.UUID
	BusinessID  uuid.UUID
	DeviceLabel *string
	IP          *string // client IP the session was created from (owner gap d)
	Location    *string // human location resolved from IP at login; nil if unresolved
	RefreshHash string
	ExpiresAt   time.Time
}

// --- mappers (row → wire) ---

func toUserView(u db.User, perms []string, roleName string) UserView {
	v := UserView{
		ID:          u.ID.String(),
		BusinessID:  u.BusinessID.String(),
		Name:        u.Name,
		Email:       u.Email,
		Phone:       u.Phone,
		Status:      u.Status,
		RoleName:    roleName,
		Permissions: perms,
		CreatedAt:   u.CreatedAt,
	}
	if u.RoleID.Valid {
		s := uuid.UUID(u.RoleID.Bytes).String()
		v.RoleID = &s
	}
	if u.HomeBranchID.Valid {
		s := uuid.UUID(u.HomeBranchID.Bytes).String()
		v.HomeBranchID = &s
	}
	if u.LastSeenAt != nil {
		s := u.LastSeenAt.UTC().Format(time.RFC3339)
		v.LastSeenAt = &s
	}
	return v
}

func toRoleView(r db.Role) RoleView {
	return RoleView{
		ID:          r.ID.String(),
		Name:        r.Name,
		Kind:        r.Kind,
		Permissions: r.Permissions,
		BranchOnly:  r.BranchOnly,
		Description: r.Description,
	}
}

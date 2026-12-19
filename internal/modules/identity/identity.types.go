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
	PIN          string `json:"pin"` // optional, for passcode-only staff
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

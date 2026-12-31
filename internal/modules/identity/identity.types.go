package identity

import (
	"servd/backend/internal/cosmos/access"
	"servd/backend/internal/cosmos/catalogue"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/auth"

	"github.com/google/uuid"
)

// PermissionItem is a catalogue entry for the owner roles UI: the stable key plus a human label.
type PermissionItem struct {
	Key       string   `json:"key"`
	Label     string   `json:"label"`
	Kind      string   `json:"kind"`
	Domain    string   `json:"domain"`
	Apps      []string `json:"apps"`
	Effect    string   `json:"effect"`
	Grantable bool     `json:"grantable"`
	Baseline  bool     `json:"baseline"`
	CodeNo    int      `json:"codeNo"`
	Requires  string   `json:"requires,omitempty"`
}

// permissionCatalogue is the Cosmos catalogue for the restaurant realm (sprint 022): every permission with
// its label, group, the apps it appears in, its effect, whether it can be handed out, and its stable
// number (which is also its SV-PERM-ERR code). The keys are the contract.
func permissionCatalogue() []PermissionItem {
	out := make([]PermissionItem, 0, 400)
	for _, p := range catalogue.All() {
		if !businessRealm(p) {
			continue
		}
		out = append(out, PermissionItem{
			Key: string(p.Key), Label: p.Label, Kind: string(p.Kind), Domain: p.Domain, Apps: p.Apps,
			Effect: string(p.Effect), Grantable: p.Grantable, Baseline: p.Baseline, CodeNo: p.CodeNo, Requires: p.Requires,
		})
	}
	return out
}

// --- wire requests ---

// SignupInput provisions a new Business + owner (RFC §5f). OTP must already be verified.
//
// Target + RedirectURI are the OPTIONAL cross-app handoff context (sprint 013): the accounts app runs
// signup on its own origin, but the new owner's session must land on the owner app's origin (a
// different origin ⇒ no shared storage). When both are present and valid, Signup also mints a one-time
// handoff code (exactly as /auth/authorize does) and returns it in TokenView.HandoffCode, so accounts
// can redirect the browser to the owner app's /auth/callback — the same return leg login uses. When
// absent, signup behaves as before and simply returns the token pair (e.g. a same-origin caller).
type SignupInput struct {
	BusinessName string `json:"businessName"`
	OwnerName    string `json:"ownerName"`
	Email        string `json:"email"`
	Phone        string `json:"phone"`
	Type         string `json:"type"`        // restaurant type (ref data)
	State        string `json:"state"`       // NG state NAME for the default branch (ref data; optional)
	LGA          string `json:"lga"`         // NG LGA NAME for the default branch (ref data; optional)
	Target       string `json:"target"`      // optional handoff target app slug (expected "owner")
	RedirectURI  string `json:"redirectUri"` // optional handoff redirect (the target app's /auth/callback)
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
	Enabled         bool `json:"enabled"`
	BackupCodesLeft int  `json:"backupCodesLeft"`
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
	// Apps is which staff apps (kitchen | waiter) this role may sign in to (sprint 020 A-02). nil/omitted ⇒
	// a default derived from the permissions (take-orders → both, else waiter); an explicit empty list is a
	// validation error — a staff role must be able to open at least one app.
	Apps []string `json:"apps"`
	// Description is the optional "Description (optional)" field on the New/Edit-role screen (#10).
	// Blank ⇒ cleared. Only meaningful for custom roles; built-ins ignore it.
	Description *string `json:"description"`
	// Actor is who is saving the role (set by the controller from the token): a role can only contain
	// permissions its author holds (D22-28).
	Actor *Actor `json:"-"`
}

type StaffInput struct {
	Name         string   `json:"name"`
	Email        string   `json:"email"`
	Phone        string   `json:"phone"`
	RoleID       string   `json:"roleId"`
	RoleIDs      []string `json:"roleIds"` // Cosmos: extra roles beyond roleId (D22-1)
	HomeBranchID string   `json:"homeBranchId"`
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
	// Sprint 022 (Cosmos): one membership holds MANY roles (D22-1), plus per-person extras and removals
	// (D22-3) and the owner's note shown to a disabled person (D22-15). nil = unchanged; a present
	// (possibly empty) list replaces the stored one.
	RoleIDs  *[]string `json:"roleIds"`
	Extras   *[]string `json:"extras"`
	Removals *[]string `json:"removals"`
	Note     *string   `json:"note"`
	// Actor is who is making the change; set by the controller from the token, never from the body.
	Actor *Actor `json:"-"`
}

// Actor is the signed-in person performing an access change: their id and what they hold, for the
// granting rule (D22-28: you can only give what you hold) and the per-field permission checks.
type Actor struct {
	UserID uuid.UUID
	Set    access.Set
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
	Email       string `json:"email"`
	Code        string `json:"code"` // the OTP, same credential /auth/login verify takes
	Target      string `json:"target"`
	RedirectURI string `json:"redirectUri"`
	// Sprint 021 (F3 direct mode): instead of {email, code}, the caller may present an IdentityToken
	// (minted by /auth/accesses after one OTP verify) plus the chosen BusinessID. This lets the access
	// picker mint a handoff code per pick without re-spending the OTP each time. Exactly one auth path is
	// used: OTP (email+code) OR identity token. BusinessID selects which membership when the identity has
	// several (multi-business/multi-role, D1).
	IdentityToken string     `json:"identityToken"`
	BusinessID    string     `json:"businessId"`
	Device        DeviceInfo `json:"-"`
}

// SignupIdentityInput is POST /auth/signup/identity (sprint 021 F5): the slimmed, identity-only signup.
// Business fields are gone — they move into the onboarding wizard.
type SignupIdentityInput struct {
	Email string `json:"email"`
	Name  string `json:"name"`
	Phone string `json:"phone"`
	Code  string `json:"code"`
}

// AccessesInput is POST /auth/accesses: verify one OTP, then list every access the identity holds
// (direct-mode login, F3). Returns a short-lived identity token the picker uses to authorize each pick.
type AccessesInput struct {
	Email  string     `json:"email"`
	Code   string     `json:"code"`
	Device DeviceInfo `json:"-"`
}

// AccessView is one pickable (business × role/app) entry in the access-selection screen (F3).
type AccessView struct {
	BusinessID   string `json:"businessId"`
	BusinessName string `json:"businessName"`
	BusinessSlug string `json:"businessSlug"`
	RoleID       string `json:"roleId,omitempty"`
	RoleName     string `json:"roleName"`
	RoleKind     string `json:"roleKind"` // owner | builtin | custom
	App          string `json:"app"`      // owner | kitchen | waiter — the app this access opens
}

// --- Onboarding wizard (sprint 021 F5/F6/F7) ---

// OnboardingCreateInput: POST /onboarding/businesses — provision a new business under the identity token
// (first-run or add-a-restaurant). State/LGA seed the default branch's address (optional).
type OnboardingCreateInput struct {
	IdentityToken string `json:"identityToken"`
	BusinessName  string `json:"businessName"`
	Type          string `json:"type"`
	State         string `json:"state"`
	LGA           string `json:"lga"`
	// Add-a-branch / copy-over (sprint 021 D6/R.4). When CopyFromBusinessID is set, the new restaurant is a
	// branch of that one: profile fields (type, cuisine, currency, timezone, branding) are copied
	// automatically, and the name is hyphenated with the new location. CopyMenu/CopyTables opt into
	// deep-copying those too (the identity must own the source).
	CopyFromBusinessID string `json:"copyFromBusinessId"`
	CopyMenu           bool   `json:"copyMenu"`
	CopyTables         bool   `json:"copyTables"`
	// Location is the new branch's location label, hyphenated onto the copied name (e.g. "Item 7" +
	// "Ibadan" → "Item 7 Ibadan"). Only used on a copy; a fresh restaurant uses BusinessName as-is.
	Location string `json:"location"`
}

// OnboardingAdvanceInput: POST /onboarding/advance — mark a wizard step done + move the cursor.
type OnboardingAdvanceInput struct {
	IdentityToken string `json:"identityToken"`
	BusinessID    string `json:"businessId"`
	Step          string `json:"step"` // profile | location | plan | payout
}

// OnboardingCompleteInput: POST /onboarding/complete — finalize (requires checkout done) + mint handoff.
type OnboardingCompleteInput struct {
	IdentityToken string     `json:"identityToken"`
	BusinessID    string     `json:"businessId"`
	Device        DeviceInfo `json:"-"`
}

// OnboardingProgressView is the resume state the wizard renders from (server owns done-ness + the gate).
type OnboardingProgressView struct {
	BusinessID   string   `json:"businessId"`
	BusinessName string   `json:"businessName"` // for "Where is {name}?" etc.
	OwnerName    string   `json:"ownerName"`    // the identity's name, for "Hi {name}" on step 1
	CurrentStep  string   `json:"currentStep"`
	StepsDone    []string `json:"stepsDone"`
	CanEnterApp  bool     `json:"canEnterApp"` // derived: checkout ('plan') done
	Completed    bool     `json:"completed"`
}

// OnboardingBusinessView is the POST /onboarding/businesses body: the new business + its initial progress.
type OnboardingBusinessView struct {
	BusinessID   string                 `json:"businessId"`
	BusinessName string                 `json:"businessName"`
	BusinessSlug string                 `json:"businessSlug"`
	Progress     OnboardingProgressView `json:"progress"`
}

// OnboardingCompleteView carries the owner handoff code the FE redirects into the owner app with.
type OnboardingCompleteView struct {
	Code   string `json:"code"`
	Target string `json:"target"` // always "owner" (a new business creates an owner)
}

// OnboardingPlan is one plan the checkout step shows (a projection of the subscription module's plan, so
// identity doesn't import subscription's view types).
type OnboardingPlan struct {
	Code     string           `json:"code"`
	Name     string           `json:"name"`
	Currency string           `json:"currency"`
	Prices   map[string]int64 `json:"prices"` // cycle → minor units
	Limits   map[string]int   `json:"limits"` // waiters/kitchens/custom_roles
	Features map[string]bool  `json:"features"`
}

// OnboardingPlansView is GET /auth/onboarding/plans.
type OnboardingPlansView struct {
	Plans []OnboardingPlan `json:"plans"`
}

// OnboardingSubscribeInput: POST /auth/onboarding/subscribe — start the subscription (card up front,
// 1-month trial), then mark the checkout ('plan') step done.
type OnboardingSubscribeInput struct {
	IdentityToken string `json:"identityToken"`
	BusinessID    string `json:"businessId"`
	PlanCode      string `json:"planCode"`
	Cycle         string `json:"cycle"` // monthly | quarterly | annual
	Email         string `json:"email"` // billing contact for the hosted add-card page
}

// OnboardingCheckoutView is the subscribe result: the hosted add-card URL (empty/mock in dev) + the
// updated progress (checkout now done ⇒ canEnterApp true).
type OnboardingCheckoutView struct {
	HostedURL string                 `json:"hostedUrl"`
	Progress  OnboardingProgressView `json:"progress"`
}

func toOnboardingProgressView(p OnboardingProgressRow) OnboardingProgressView {
	done := p.StepsDone
	if done == nil {
		done = []string{}
	}
	completed := false
	for _, s := range done {
		if s == "plan" {
			completed = true // checkout done ⇒ can enter app
		}
	}
	return OnboardingProgressView{
		BusinessID: p.BusinessID.String(), CurrentStep: p.CurrentStep, StepsDone: done,
		CanEnterApp: completed, Completed: p.CompletedAt != nil,
	}
}

func toOnboardingBusinessView(b BusinessRow, p OnboardingProgressRow) OnboardingBusinessView {
	return OnboardingBusinessView{
		BusinessID: b.ID.String(), BusinessName: b.Name, BusinessSlug: b.Slug,
		Progress: toOnboardingProgressView(p),
	}
}

// AccessesView is the /auth/accesses body: the identity, a short-lived identity token, and the flattened
// access list. An empty list ⇒ the FE routes into onboarding (zero-access guard, F6).
type AccessesView struct {
	IdentityID    string       `json:"identityId"`
	DisplayName   string       `json:"displayName"`
	Email         string       `json:"email"`
	IdentityToken string       `json:"identityToken"`
	ExpiresIn     int          `json:"expiresInSeconds"`
	Accesses      []AccessView `json:"accesses"`
}

// AuthorizeView is the authorize success body: the opaque one-time code plus the (validated) redirect
// the caller should send the browser to (echoed back so the FE has a single source for the next hop).
type AuthorizeView struct {
	Code        string `json:"code"`
	RedirectURI string `json:"redirectUri"`
	// When the signed-in account's role doesn't match the app it tried to open, the server still mints
	// a code (bound to the account's REAL audience) and names the app it SHOULD open, so the accounts
	// front door can redirect the user there ("Signing you in as <name> (<role>)…") instead of dead-
	// ending. Empty on a normal match, and also empty when the correct app is ambiguous (the FE then
	// shows the pick-an-app interstitial). The FE maps CorrectedTarget → that app's callback URL (env)
	// and redirects to <callback>?code=<Code>; RedirectURI is left blank on a corrected result because
	// the server doesn't know the other apps' origins — the client owns that mapping.
	CorrectedTarget string `json:"correctedTarget,omitempty"`
	RoleName        string `json:"roleName,omitempty"`
	DisplayName     string `json:"displayName,omitempty"`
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
//
// HandoffCode is set ONLY by signup when cross-app handoff context was supplied (SignupInput.Target +
// RedirectURI): it is a one-time code the caller exchanges at the target app's /auth/callback, the
// same mechanism /auth/authorize → /auth/exchange uses. Omitted (empty) on login, on signup without
// handoff context, and on exchange — those callers already hold the session on the right origin.
type TokenView struct {
	Tokens      auth.TokenPair `json:"tokens"`
	User        UserView       `json:"user"`
	HandoffCode string         `json:"handoffCode,omitempty"`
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
	BranchIDs    []string  `json:"branchIds"`  // #11: full branch visibility set; empty = all branches
	LastSeenAt   *string   `json:"lastSeenAt"` // #8: last sign-in/activity; null for a never-signed-in (invited) staffer
	CreatedAt    time.Time `json:"createdAt"`
	// Cosmos (sprint 022): every role this person holds, their one-off extras and removals, and the note
	// shown if their access is paused.
	RoleIDs    []string `json:"roleIds"`
	Extras     []string `json:"extras"`
	Removals   []string `json:"removals"`
	StatusNote *string  `json:"statusNote"`
}

type RoleView struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Permissions []string `json:"permissions"`
	BranchOnly  bool     `json:"branchOnly"`
	Description *string  `json:"description"` // #10
	// Apps is the staff apps this role may sign in to: a subset of ["kitchen","waiter"]; [] for the owner.
	Apps []string `json:"apps"`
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
	BusinessRow           = db.Business
	BranchRow             = db.Branch
	RoleRow               = db.Role
	UserRow               = db.User
	CredentialRow         = db.Credential
	SessionRow            = db.Session
	SessionListRow        = db.ListSessionsRow // sessions + user_name join for the signed-in-devices list
	TableTokenRow         = db.TableToken
	IdentityRow           = db.Identity                      // sprint 021: the global person
	GrantRow              = db.MembershipGrant               // one per-person extra ('grant') or removal ('revoke')
	MembershipRow         = db.ListMembershipsForIdentityRow // sprint 021: an access row (user + business + role) for the picker
	OnboardingProgressRow = db.OnboardingProgress            // sprint 021: the resumable wizard state
)

// NewUser is the input for creating a user row (owner or staff). RoleID/HomeBranchID are optional.
type NewUser struct {
	BusinessID   uuid.UUID
	IdentityID   uuid.UUID // sprint 021: the person this membership belongs to (NOT NULL)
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
		Permissions: withLegacyNames(perms),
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
		Apps:        appsOrEmpty(r.Apps),
	}
}

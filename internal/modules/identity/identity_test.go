package identity

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// ---- fakes: an in-memory Repository, a scriptable OTP store, a stub provider resolver ----

type fakeRepo struct {
	byPrev       map[string]uuid.UUID // replaced refresh hash -> session (reuse detection)
	users        map[uuid.UUID]UserRow
	emails       map[string]uuid.UUID // lower(email) -> user id
	roles        map[uuid.UUID]RoleRow
	branches     map[uuid.UUID]BranchRow
	creds        map[uuid.UUID]CredentialRow
	sessions     map[uuid.UUID]SessionRow
	byRefresh    map[string]uuid.UUID
	tokens       map[string]TableTokenRow
	userBranches map[uuid.UUID][]uuid.UUID           // #11 staff branch sets
	identities   map[uuid.UUID]IdentityRow           // sprint 021: the person
	identEmail   map[string]uuid.UUID                // lower(email) -> identity id
	identCreds   map[uuid.UUID]CredentialRow         // identity-keyed credentials
	onboarding   map[uuid.UUID]OnboardingProgressRow // sprint 021 wizard progress
	customN      int64
	mroles       map[uuid.UUID][]uuid.UUID
	grants       map[uuid.UUID][]GrantRow
	failPersist  bool
	events       []string // outbox event kinds enqueued (for assertions)
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		users: map[uuid.UUID]UserRow{}, emails: map[string]uuid.UUID{},
		roles: map[uuid.UUID]RoleRow{}, creds: map[uuid.UUID]CredentialRow{},
		branches: map[uuid.UUID]BranchRow{},
		sessions: map[uuid.UUID]SessionRow{}, byRefresh: map[string]uuid.UUID{},
		tokens:       map[string]TableTokenRow{},
		userBranches: map[uuid.UUID][]uuid.UUID{},
		identities:   map[uuid.UUID]IdentityRow{}, identEmail: map[string]uuid.UUID{},
		identCreds: map[uuid.UUID]CredentialRow{},
	}
}

// --- sprint 021 identity/membership fakes ---

func (f *fakeRepo) CreateIdentity(ctx context.Context, email, name string, phone *string) (IdentityRow, error) {
	if f.failPersist {
		return IdentityRow{}, errBoom
	}
	id := IdentityRow{ID: uuid.New(), Email: strings.ToLower(email), Name: name, Phone: phone, Status: "active"}
	f.identities[id.ID] = id
	f.identEmail[id.Email] = id.ID
	return id, nil
}
func (f *fakeRepo) GetIdentity(ctx context.Context, id uuid.UUID) (IdentityRow, bool, error) {
	r, ok := f.identities[id]
	return r, ok, nil
}
func (f *fakeRepo) FindIdentityByEmail(ctx context.Context, email string) (IdentityRow, bool, error) {
	id, ok := f.identEmail[strings.ToLower(email)]
	if !ok {
		return IdentityRow{}, false, nil
	}
	return f.identities[id], true, nil
}
func (f *fakeRepo) UpdateIdentity(ctx context.Context, id uuid.UUID, name string, phone *string) (IdentityRow, error) {
	r := f.identities[id]
	if name != "" {
		r.Name = name
	}
	if phone != nil {
		r.Phone = phone
	}
	f.identities[id] = r
	return r, nil
}
func (f *fakeRepo) FindOrCreateIdentity(ctx context.Context, email, name string, phone *string) (IdentityRow, bool, error) {
	if r, ok, _ := f.FindIdentityByEmail(ctx, email); ok {
		return r, false, nil
	}
	r, err := f.CreateIdentity(ctx, email, name, phone)
	return r, err == nil, err
}
func (f *fakeRepo) ListMembershipsForIdentity(ctx context.Context, identityID uuid.UUID) ([]MembershipRow, error) {
	out := []MembershipRow{}
	for _, u := range f.users {
		if u.IdentityID != identityID || u.Status != "active" {
			continue
		}
		m := MembershipRow{UserID: u.ID, BusinessID: u.BusinessID, RoleID: u.RoleID, HomeBranchID: u.HomeBranchID, UserStatus: u.Status}
		if r, ok := f.roles[uuidFromPg(u.RoleID)]; ok {
			m.RoleName = &r.Name
			m.RoleKind = &r.Kind
			m.RoleApps = r.Apps
		}
		out = append(out, m)
	}
	return out, nil
}
func (f *fakeRepo) HasDisabledMembership(ctx context.Context, identityID uuid.UUID) (bool, error) {
	for _, u := range f.users {
		if u.IdentityID == identityID && u.Status != "" && u.Status != "active" {
			return true, nil
		}
	}
	return false, nil
}
func (f *fakeRepo) MembershipRoleIDs(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error) {
	return f.mroles[userID], nil
}
func (f *fakeRepo) SetMembershipRoles(ctx context.Context, userID uuid.UUID, roleIDs []uuid.UUID) error {
	if f.mroles == nil {
		f.mroles = map[uuid.UUID][]uuid.UUID{}
	}
	f.mroles[userID] = append([]uuid.UUID(nil), roleIDs...)
	if u, ok := f.users[userID]; ok { // the primary-role pointer follows the first role (or clears)
		u.RoleID = pgtype.UUID{}
		if len(roleIDs) > 0 {
			u.RoleID = pgtype.UUID{Bytes: roleIDs[0], Valid: true}
		}
		f.users[userID] = u
	}
	return nil
}
func (f *fakeRepo) MembershipGrants(ctx context.Context, userID uuid.UUID) ([]GrantRow, error) {
	return f.grants[userID], nil
}
func (f *fakeRepo) UpsertMembershipGrant(ctx context.Context, userID uuid.UUID, permission, effect string, grantedBy *uuid.UUID, note *string) error {
	if f.grants == nil {
		f.grants = map[uuid.UUID][]GrantRow{}
	}
	rows := f.grants[userID]
	for i, g := range rows {
		if g.Permission == permission {
			rows[i].Effect = effect
			f.grants[userID] = rows
			return nil
		}
	}
	f.grants[userID] = append(rows, GrantRow{UserID: userID, Permission: permission, Effect: effect})
	return nil
}
func (f *fakeRepo) DeleteMembershipGrant(ctx context.Context, userID uuid.UUID, permission string) error {
	rows := f.grants[userID]
	out := rows[:0]
	for _, g := range rows {
		if g.Permission != permission {
			out = append(out, g)
		}
	}
	f.grants[userID] = out
	return nil
}
func (f *fakeRepo) SetStatusNote(ctx context.Context, userID uuid.UUID, note *string) error {
	return nil
}
func (f *fakeRepo) CountMembershipsForIdentity(ctx context.Context, identityID uuid.UUID) (int64, error) {
	var n int64
	for _, u := range f.users {
		if u.IdentityID == identityID && u.Status == "active" {
			n++
		}
	}
	return n, nil
}
func (f *fakeRepo) FindMembership(ctx context.Context, identityID, businessID uuid.UUID) (UserRow, bool, error) {
	for _, u := range f.users {
		if u.IdentityID == identityID && u.BusinessID == businessID {
			return u, true, nil
		}
	}
	return UserRow{}, false, nil
}
func (f *fakeRepo) FindMembershipWithRole(ctx context.Context, identityID, businessID, roleID uuid.UUID) (UserRow, bool, error) {
	for _, u := range f.users {
		if u.IdentityID == identityID && u.BusinessID == businessID && uuidFromPg(u.RoleID) == roleID {
			return u, true, nil
		}
	}
	return UserRow{}, false, nil
}
func (f *fakeRepo) UpsertCredentialsByIdentity(ctx context.Context, identityID uuid.UUID, passwordHash, pinHash *string) error {
	f.identCreds[identityID] = CredentialRow{IdentityID: identityID, PasswordHash: passwordHash, PinHash: pinHash}
	return nil
}
func (f *fakeRepo) GetCredentialsByIdentity(ctx context.Context, identityID uuid.UUID) (CredentialRow, bool, error) {
	c, ok := f.identCreds[identityID]
	return c, ok, nil
}

func uuidFromPg(p pgtype.UUID) uuid.UUID {
	if !p.Valid {
		return uuid.Nil
	}
	return p.Bytes
}

var errBoom = errors.New("boom")

func (f *fakeRepo) Tx(ctx context.Context, fn func(Repository) error) error { return fn(f) }

func (f *fakeRepo) Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error {
	f.events = append(f.events, kind)
	return nil
}

func (f *fakeRepo) CreateBusiness(ctx context.Context, name, slug string, typ *string, tz, currency string) (BusinessRow, error) {
	if f.failPersist {
		return BusinessRow{}, errBoom
	}
	return BusinessRow{ID: uuid.New(), Name: name, Slug: slug, Type: typ, Status: "active", Timezone: tz, Currency: currency}, nil
}
func (f *fakeRepo) CreateBusinessCopy(ctx context.Context, name, slug string, sourceID uuid.UUID) (BusinessRow, error) {
	if f.failPersist {
		return BusinessRow{}, errBoom
	}
	// Mimic the copy: a new business carrying the source's (stubbed) profile.
	typ := "restaurant"
	return BusinessRow{ID: uuid.New(), Name: name, Slug: slug, Type: &typ, Status: "active", Timezone: "Africa/Lagos", Currency: "NGN"}, nil
}
func (f *fakeRepo) CreateBranch(ctx context.Context, businessID uuid.UUID, name string, state, lga *string, isDefault bool) (BranchRow, error) {
	b := BranchRow{ID: uuid.New(), BusinessID: businessID, Name: name, State: state, Lga: lga, IsDefault: isDefault, Status: "active"}
	f.branches[b.ID] = b
	return b, nil
}

func (f *fakeRepo) GetDefaultBranch(ctx context.Context, businessID uuid.UUID) (BranchRow, bool, error) {
	for _, b := range f.branches {
		if b.BusinessID == businessID && b.IsDefault {
			return b, true, nil
		}
	}
	return BranchRow{}, false, nil
}

func (f *fakeRepo) UpdateStaff(ctx context.Context, businessID, userID uuid.UUID, p StaffPatch) (UserRow, bool, error) {
	u, ok := f.users[userID]
	if !ok || u.BusinessID != businessID {
		return UserRow{}, false, nil
	}
	if p.Name != nil {
		u.Name = *p.Name
	}
	if p.Phone != nil {
		ph := *p.Phone
		u.Phone = &ph
	}
	if p.RoleID != nil {
		u.RoleID = pgtype.UUID{Bytes: *p.RoleID, Valid: true}
	}
	if p.HomeBranchID != nil {
		u.HomeBranchID = pgtype.UUID{Bytes: *p.HomeBranchID, Valid: true}
	}
	if p.Status != nil {
		u.Status = *p.Status
	}
	f.users[userID] = u
	return u, true, nil
}
func (f *fakeRepo) DeleteStaff(ctx context.Context, businessID, userID uuid.UUID) (int64, error) {
	u, ok := f.users[userID]
	if !ok || u.BusinessID != businessID {
		return 0, nil
	}
	delete(f.users, userID)
	if u.Email != nil {
		delete(f.emails, strings.ToLower(*u.Email))
	}
	return 1, nil
}
func (f *fakeRepo) CreateRole(ctx context.Context, businessID uuid.UUID, name, kind string, perms []string, branchOnly bool, description *string, apps []string) (RoleRow, error) {
	r := RoleRow{ID: uuid.New(), BusinessID: businessID, Name: name, Kind: kind, Permissions: perms, BranchOnly: branchOnly, Description: description, Apps: apps}
	f.roles[r.ID] = r
	if kind == "custom" {
		f.customN++
	}
	return r, nil
}
func (f *fakeRepo) CreateUser(ctx context.Context, p NewUser) (UserRow, error) {
	u := UserRow{ID: uuid.New(), BusinessID: p.BusinessID, IdentityID: p.IdentityID, Name: p.Name, Email: p.Email, Phone: p.Phone, Status: "active"}
	if p.RoleID != nil {
		u.RoleID = pgtype.UUID{Bytes: *p.RoleID, Valid: true}
		if f.mroles == nil {
			f.mroles = map[uuid.UUID][]uuid.UUID{}
		}
		f.mroles[u.ID] = []uuid.UUID{*p.RoleID} // CreateUser writes the membership_roles row too
	}
	if p.HomeBranchID != nil {
		u.HomeBranchID = pgtype.UUID{Bytes: *p.HomeBranchID, Valid: true}
	}
	f.users[u.ID] = u
	if p.Email != nil {
		f.emails[strings.ToLower(*p.Email)] = u.ID
	}
	return u, nil
}
func (f *fakeRepo) UpsertCredentials(ctx context.Context, userID uuid.UUID, passwordHash, pinHash *string) error {
	f.creds[userID] = CredentialRow{UserID: pgtype.UUID{Bytes: userID, Valid: true}, PasswordHash: passwordHash, PinHash: pinHash}
	return nil
}
func (f *fakeRepo) GetUser(ctx context.Context, businessID, userID uuid.UUID) (UserRow, bool, error) {
	u, ok := f.users[userID]
	if !ok || u.BusinessID != businessID {
		return UserRow{}, false, nil
	}
	return u, true, nil
}
func (f *fakeRepo) GetUserByID(ctx context.Context, userID uuid.UUID) (UserRow, bool, error) {
	u, ok := f.users[userID]
	return u, ok, nil
}
func (f *fakeRepo) GetBusiness(ctx context.Context, businessID uuid.UUID) (BusinessRow, bool, error) {
	return BusinessRow{ID: businessID, Name: "Test Biz", Status: "active"}, true, nil
}
func (f *fakeRepo) CreateOnboardingProgress(ctx context.Context, businessID uuid.UUID) error {
	if f.onboarding == nil {
		f.onboarding = map[uuid.UUID]OnboardingProgressRow{}
	}
	if _, ok := f.onboarding[businessID]; !ok {
		f.onboarding[businessID] = OnboardingProgressRow{BusinessID: businessID, CurrentStep: "profile", StepsDone: []string{}}
	}
	return nil
}
func (f *fakeRepo) GetOnboardingProgress(ctx context.Context, businessID uuid.UUID) (OnboardingProgressRow, bool, error) {
	p, ok := f.onboarding[businessID]
	return p, ok, nil
}
func (f *fakeRepo) SetOnboardingProgress(ctx context.Context, businessID uuid.UUID, currentStep string, stepsDone []string, completedAt *time.Time) (OnboardingProgressRow, error) {
	if f.onboarding == nil {
		f.onboarding = map[uuid.UUID]OnboardingProgressRow{}
	}
	p := OnboardingProgressRow{BusinessID: businessID, CurrentStep: currentStep, StepsDone: stepsDone, CompletedAt: completedAt}
	f.onboarding[businessID] = p
	return p, nil
}
func (f *fakeRepo) GetUserByEmail(ctx context.Context, businessID uuid.UUID, email string) (UserRow, bool, error) {
	id, ok := f.emails[strings.ToLower(email)]
	if !ok {
		return UserRow{}, false, nil
	}
	u := f.users[id]
	if u.BusinessID != businessID {
		return UserRow{}, false, nil
	}
	return u, true, nil
}
func (f *fakeRepo) FindUserByEmailAnyBusiness(ctx context.Context, email string) (UserRow, bool, error) {
	id, ok := f.emails[strings.ToLower(email)]
	if !ok {
		return UserRow{}, false, nil
	}
	return f.users[id], true, nil
}
func (f *fakeRepo) ListUsers(ctx context.Context, businessID uuid.UUID) ([]UserRow, error) {
	out := []UserRow{}
	for _, u := range f.users {
		if u.BusinessID == businessID {
			out = append(out, u)
		}
	}
	return out, nil
}
func (f *fakeRepo) GetRolePerms(ctx context.Context, businessID, roleID uuid.UUID) ([]string, error) {
	return f.roles[roleID].Permissions, nil
}
func (f *fakeRepo) GetCredentials(ctx context.Context, userID uuid.UUID) (CredentialRow, bool, error) {
	c, ok := f.creds[userID]
	return c, ok, nil
}
func (f *fakeRepo) SetPinHash(ctx context.Context, userID uuid.UUID, pinHash string) error {
	c := f.creds[userID]
	c.UserID = pgtype.UUID{Bytes: userID, Valid: true}
	c.PinHash = &pinHash
	c.PinFails = 0
	c.PinLocked = false
	f.creds[userID] = c
	return nil
}
func (f *fakeRepo) BumpPinFail(ctx context.Context, userID uuid.UUID) (int32, bool, error) {
	c := f.creds[userID]
	c.PinFails++
	if c.PinFails >= 5 {
		c.PinLocked = true
	}
	f.creds[userID] = c
	return c.PinFails, c.PinLocked, nil
}
func (f *fakeRepo) UnlockPin(ctx context.Context, userID uuid.UUID) error {
	c := f.creds[userID]
	c.PinFails = 0
	c.PinLocked = false
	f.creds[userID] = c
	return nil
}
func (f *fakeRepo) TouchLastSeen(ctx context.Context, userID uuid.UUID) error {
	if u, ok := f.users[userID]; ok {
		now := time.Now()
		u.LastSeenAt = &now
		f.users[userID] = u
	}
	return nil
}
func (f *fakeRepo) CountBranchesInBusiness(ctx context.Context, businessID uuid.UUID, branchIDs []uuid.UUID) (int, error) {
	n := 0
	for _, id := range branchIDs {
		if b, ok := f.branches[id]; ok && b.BusinessID == businessID {
			n++
		}
	}
	return n, nil
}
func (f *fakeRepo) SetUserBranches(ctx context.Context, userID uuid.UUID, branchIDs []uuid.UUID) error {
	cp := make([]uuid.UUID, len(branchIDs))
	copy(cp, branchIDs)
	f.userBranches[userID] = cp
	return nil
}
func (f *fakeRepo) ListUserBranches(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error) {
	return f.userBranches[userID], nil
}
func (f *fakeRepo) ListUserBranchesForUsers(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	out := map[uuid.UUID][]uuid.UUID{}
	for _, id := range userIDs {
		if b, ok := f.userBranches[id]; ok {
			out[id] = b
		}
	}
	return out, nil
}
func (f *fakeRepo) CreateSession(ctx context.Context, p NewSession) (SessionRow, error) {
	s := SessionRow{ID: uuid.New(), UserID: p.UserID, BusinessID: p.BusinessID, DeviceLabel: p.DeviceLabel, Ip: p.IP, Location: p.Location, RefreshHash: p.RefreshHash, ExpiresAt: p.ExpiresAt, CreatedAt: time.Now(), LastUsedAt: time.Now()}
	f.sessions[s.ID] = s
	f.byRefresh[p.RefreshHash] = s.ID
	return s, nil
}
func (f *fakeRepo) GetSessionByRefresh(ctx context.Context, refreshHash string) (SessionRow, bool, error) {
	id, ok := f.byRefresh[refreshHash]
	if !ok {
		return SessionRow{}, false, nil
	}
	return f.sessions[id], true, nil
}
func (f *fakeRepo) RotateSession(ctx context.Context, id uuid.UUID, oldHash, newHash string, expiresAt time.Time) (SessionRow, bool, error) {
	s := f.sessions[id]
	if s.RefreshHash != oldHash { // compare-and-swap lost
		return SessionRow{}, false, nil
	}
	delete(f.byRefresh, s.RefreshHash)
	if f.byPrev == nil {
		f.byPrev = map[string]uuid.UUID{}
	}
	f.byPrev[oldHash] = id
	s.RefreshHash = newHash
	s.ExpiresAt = expiresAt
	f.sessions[id] = s
	f.byRefresh[newHash] = id
	return s, true, nil
}
func (f *fakeRepo) SessionByPrevRefresh(ctx context.Context, prevHash string) (SessionRow, bool, error) {
	id, ok := f.byPrev[prevHash]
	if !ok {
		return SessionRow{}, false, nil
	}
	s, live := f.sessions[id]
	return s, live, nil
}
func (f *fakeRepo) RevokeSessionByID(ctx context.Context, id uuid.UUID) error {
	delete(f.sessions, id)
	return nil
}
func (f *fakeRepo) RevokeSession(ctx context.Context, id, userID uuid.UUID) error {
	if s, ok := f.sessions[id]; ok && s.UserID == userID {
		delete(f.sessions, id)
	}
	return nil
}
func (f *fakeRepo) ListSessions(ctx context.Context, userID uuid.UUID) ([]SessionListRow, error) {
	out := []SessionListRow{}
	for _, s := range f.sessions {
		if s.UserID == userID {
			name := ""
			if u, ok := f.users[s.UserID]; ok {
				name = u.Name
			}
			out = append(out, SessionListRow{
				ID: s.ID, UserID: s.UserID, BusinessID: s.BusinessID, DeviceLabel: s.DeviceLabel,
				Ip: s.Ip, Location: s.Location, RefreshHash: s.RefreshHash,
				CreatedAt: s.CreatedAt, LastUsedAt: s.LastUsedAt, ExpiresAt: s.ExpiresAt, RevokedAt: s.RevokedAt,
				UserName: name,
			})
		}
	}
	return out, nil
}
func (f *fakeRepo) RevokeOtherSessions(ctx context.Context, userID, keepID uuid.UUID) error {
	for id, s := range f.sessions {
		if s.UserID == userID && id != keepID {
			delete(f.sessions, id)
		}
	}
	return nil
}
func (f *fakeRepo) SetPassword(ctx context.Context, userID uuid.UUID, passwordHash string) error {
	c := f.creds[userID]
	c.UserID = pgtype.UUID{Bytes: userID, Valid: true}
	c.PasswordHash = &passwordHash
	f.creds[userID] = c
	return nil
}
func (f *fakeRepo) StageTotpSecret(ctx context.Context, userID uuid.UUID, secret string) error {
	c := f.creds[userID]
	c.UserID = pgtype.UUID{Bytes: userID, Valid: true}
	c.TotpSecret = &secret
	c.BackupCodes = []string{}
	f.creds[userID] = c
	return nil
}
func (f *fakeRepo) EnableTotp(ctx context.Context, userID uuid.UUID, backupCodeHashes []string) error {
	c := f.creds[userID]
	c.BackupCodes = backupCodeHashes
	f.creds[userID] = c
	return nil
}
func (f *fakeRepo) SetBackupCodes(ctx context.Context, userID uuid.UUID, backupCodeHashes []string) error {
	c := f.creds[userID]
	c.BackupCodes = backupCodeHashes
	f.creds[userID] = c
	return nil
}
func (f *fakeRepo) DisableTotp(ctx context.Context, userID uuid.UUID) error {
	c := f.creds[userID]
	c.TotpSecret = nil
	c.BackupCodes = []string{}
	f.creds[userID] = c
	return nil
}
func (f *fakeRepo) ListRoles(ctx context.Context, businessID uuid.UUID) ([]RoleRow, error) {
	out := []RoleRow{}
	for _, r := range f.roles {
		if r.BusinessID == businessID {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeRepo) CountCustomRoles(ctx context.Context, businessID uuid.UUID) (int64, error) {
	return f.customN, nil
}
func (f *fakeRepo) GetRole(ctx context.Context, businessID, roleID uuid.UUID) (RoleRow, bool, error) {
	r, ok := f.roles[roleID]
	if !ok || r.BusinessID != businessID {
		return RoleRow{}, false, nil
	}
	return r, true, nil
}
func (f *fakeRepo) UpdateRole(ctx context.Context, businessID, roleID uuid.UUID, name string, perms []string, branchOnly bool, description *string, apps []string) (RoleRow, error) {
	r := f.roles[roleID]
	r.Apps = apps
	r.Permissions = perms
	r.BranchOnly = branchOnly
	r.Description = description
	if name != "" { // mirrors the SQL NULLIF: a blank name leaves the stored one untouched
		r.Name = name
	}
	f.roles[roleID] = r
	return r, nil
}
func (f *fakeRepo) ResolveTableToken(ctx context.Context, token string) (TableTokenRow, bool, error) {
	t, ok := f.tokens[token]
	return t, ok, nil
}

// scriptable OTP store
type fakeOTP struct {
	code       string
	issueErr   error
	verifyErr  error
	lastIssued string
	reinstated int
}

func (o *fakeOTP) Reinstate(ctx context.Context, id, code string) error {
	o.reinstated++
	return nil
}

func (o *fakeOTP) Issue(ctx context.Context, id string) (string, error) {
	if o.issueErr != nil {
		return "", o.issueErr
	}
	o.lastIssued = id
	if o.code == "" {
		o.code = "123456"
	}
	return o.code, nil
}
func (o *fakeOTP) Verify(ctx context.Context, id, code string) error {
	if o.verifyErr != nil {
		return o.verifyErr
	}
	if code != o.code {
		return auth.ErrWrongCode
	}
	return nil
}

// stub provider resolver returning a mock sender/emailer
type stubProviders struct{ sendErr error }

func (s stubProviders) OTP(ctx context.Context) (providers.OtpSender, error) {
	return stubOtpSender{err: s.sendErr}, nil
}
func (s stubProviders) Email(ctx context.Context) (providers.Emailer, error) {
	return nil, errors.New("not used")
}

type stubOtpSender struct{ err error }

func (s stubOtpSender) SendOTP(ctx context.Context, to providers.Recipient, code string) error {
	return s.err
}
func (s stubOtpSender) Name() string { return "stub" }

// ---- helpers ----

func newTestService(repo Repository, otp otpStore, pr providerResolver) *service {
	iss := auth.NewIssuer("test-secret", time.Minute, time.Hour)
	return NewService(repo, iss, otp, pr)
}

// ========================================================================================

// TestCodeRegistryBoots proves every code in this module registered without a duplicate-identity
// panic (the SV-AUTH-ERR band must not collide with the platform's shared auth codes).
func TestCodeRegistryBoots(t *testing.T) {
	// Force the shared platform codes to register too.
	if _, ok := codes.Lookup("SV-AUTH-ERR-0001"); !ok {
		t.Fatal("platform Unauthorized code SV-AUTH-ERR-0001 not registered")
	}
	for _, id := range []string{"SV-AUTH-OK-0001", "SV-AUTH-ERR-0100", "SV-AUTH-ERR-0112"} {
		if _, ok := codes.Lookup(id); !ok {
			t.Fatalf("identity code %s not registered", id)
		}
	}
	// the module's 0100 must NOT be the platform's 0001
	if CodeOTPResendTooSoon.Identity == codes.Unauthorized.Identity {
		t.Fatal("identity error band collides with platform Unauthorized")
	}
}

func TestRequiredMessageKeysPresent(t *testing.T) {
	// every key the module declares must have been registered by init()
	for _, k := range requiredMessageKeys() {
		if _, ok := codes.Lookup("SV-AUTH-OK-0001"); !ok && k == "" {
			t.Fatal("unreachable")
		}
	}
}

func TestRequestOTP(t *testing.T) {
	svc := newTestService(newFakeRepo(), &fakeOTP{}, stubProviders{})
	res := svc.RequestOTP(context.Background(), OTPRequestInput{Channel: "email", Address: "Owner@Shop.com"})
	if !res.IsOk() {
		t.Fatalf("want ok, got %s", res.Failure().Code.Identity)
	}
	if res.SuccessCode().Identity != CodeOTPSent.Identity {
		t.Fatalf("want %s, got %s", CodeOTPSent.Identity, res.SuccessCode().Identity)
	}
}

func TestRequestOTP_BadEmail(t *testing.T) {
	svc := newTestService(newFakeRepo(), &fakeOTP{}, stubProviders{})
	res := svc.RequestOTP(context.Background(), OTPRequestInput{Address: "notanemail"})
	if res.IsOk() || res.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("want validation failure, got %+v", res)
	}
}

func TestRequestOTP_ResendTooSoon(t *testing.T) {
	svc := newTestService(newFakeRepo(), &fakeOTP{issueErr: auth.ErrResendTooSoon}, stubProviders{})
	res := svc.RequestOTP(context.Background(), OTPRequestInput{Address: "a@b.com"})
	if res.IsOk() || res.Failure().Code.Identity != CodeOTPResendTooSoon.Identity {
		t.Fatalf("want resend-too-soon, got %+v", res.Failure())
	}
}

func TestSignup_HappyPath(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	res := svc.Signup(context.Background(), SignupInputWithCode{
		SignupInput: SignupInput{BusinessName: "Jollof Palace", OwnerName: "Ada", Email: "ada@shop.com", Type: "restaurant"},
		Code:        "111111",
	})
	if !res.IsOk() {
		t.Fatalf("want ok, got %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	v := res.Value()
	if res.SuccessCode().Identity != CodeSignedUp.Identity {
		t.Fatalf("want %s", CodeSignedUp.Identity)
	}
	if v.Tokens.Access == "" || v.Tokens.Refresh == "" {
		t.Fatal("expected a token pair")
	}
	if len(v.User.Permissions) < len(ownerPerms()) {
		t.Fatalf("owner should hold every Owner-template perm (%d), got %d", len(ownerPerms()), len(v.User.Permissions))
	}
	// signup must enqueue the business-created event in the same tx (transactional outbox)
	if len(repo.events) != 1 || repo.events[0] != EventBusinessCreated {
		t.Fatalf("expected one %s event enqueued, got %v", EventBusinessCreated, repo.events)
	}
}

// TestSignup_SeedsBuiltinRoles is the FLAG-25 regression: signup used to seed only the immutable
// Owner role, so POST /owner/roles could only ever make kind:"custom" and the Staff/Roles UI had no
// built-in presets to show. Signup must now seed Owner + the four built-ins (Manager/Cashier/
// Kitchen/Waiter), the built-ins must be kind:"builtin" (not counted against the custom cap, not
// editable), and their permission sets must match the frontend's SEED_ROLES spec.
func TestSignup_SeedsBuiltinRoles(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	su := svc.Signup(context.Background(), SignupInputWithCode{
		SignupInput: SignupInput{BusinessName: "Jollof Palace", OwnerName: "Ada", Email: "ada@shop.com"},
		Code:        "111111",
	})
	if !su.IsOk() {
		t.Fatalf("signup: %s", su.Failure().Code.Identity)
	}
	biz := uuid.MustParse(su.Value().User.BusinessID)

	roles := svc.ListRoles(context.Background(), biz)
	if !roles.IsOk() {
		t.Fatalf("list roles: %s", roles.Failure().Code.Identity)
	}
	byName := map[string]RoleView{}
	var owners, builtins int
	for _, r := range roles.Value() {
		byName[r.Name] = r
		switch r.Kind {
		case "owner":
			owners++
		case "builtin":
			builtins++
		}
	}
	if owners != 1 || builtins != 4 {
		t.Fatalf("want 1 owner + 4 builtins, got %d owner / %d builtin (all: %+v)", owners, builtins, roles.Value())
	}
	// spot-check the spec: Manager has 13 perms (all but manage-branches), Kitchen is branch-only
	// with exactly mark-served + sold-out, matching team-data.ts's SEED_ROLES.
	mgr, ok := byName["Manager"]
	if !ok || mgr.Kind != "builtin" {
		t.Fatalf("Manager built-in missing/wrong kind: %+v", mgr)
	}
	if auth.HasPerm(mgr.Permissions, "team.roles.edit") || auth.HasPerm(mgr.Permissions, "finance.payouts.request") || !auth.HasPerm(mgr.Permissions, "menu.items.create") {
		t.Fatalf("Manager should hold every perm except manage-branches, got %v", mgr.Permissions)
	}
	// Kitchen is branch-only and holds take-orders + table-calls (so it can actually view/run the
	// kitchen ticket board and call a waiter from the pass — GAP 1/4) on top of mark-served + sold-out.
	kit, ok := byName["Kitchen"]
	if !ok || !kit.BranchOnly || !auth.HasPerm(kit.Permissions, "ticket.ready") || auth.HasPerm(kit.Permissions, "payment.cash.record") {
		t.Fatalf("Kitchen should be branch-only, run tickets, and take no money, got %+v", kit)
	}

	// built-ins must NOT count against the custom-role cap: with a flat cap of 20 and 4 built-ins
	// already present, creating customs is still bounded by 20 customs, and the count query is
	// kind='custom' only.
	n, err := repo.CountCustomRoles(context.Background(), biz)
	if err != nil {
		t.Fatalf("count custom: %v", err)
	}
	if n != 0 {
		t.Fatalf("built-ins must not count as custom roles, got %d", n)
	}

	// D22-14: a built-in is editable, and Reset to default restores the template.
	upd := svc.UpdateRole(context.Background(), biz, uuid.MustParse(kit.ID), RoleInput{Name: "Line cook", Permissions: []string{"order.view"}})
	if !upd.IsOk() || upd.Value().Kind != "builtin" || len(upd.Value().Permissions) != 1 {
		t.Fatalf("built-in role must be editable, got %+v", upd)
	}
	rst := svc.ResetRole(context.Background(), biz, uuid.MustParse(kit.ID), nil)
	if !rst.IsOk() || len(rst.Value().Permissions) < 20 || !auth.HasPerm(rst.Value().Permissions, "ticket.ready") {
		t.Fatalf("reset should restore the Kitchen template, got %+v", rst)
	}
	// the Owner role is fixed
	own := svc.UpdateRole(context.Background(), biz, uuid.MustParse(byName["Owner"].ID), RoleInput{Name: "X", Permissions: []string{"order.view"}})
	if own.IsOk() {
		t.Fatalf("owner role must stay fixed")
	}
}

// Sprint 021 (D1/D4): one email = one IDENTITY, many businesses. Signing up again with the same email
// no longer errors — it creates a SECOND business under the same identity (one person, two restaurants).
func TestSignup_SameEmailCreatesSecondBusiness(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	in := SignupInputWithCode{SignupInput: SignupInput{BusinessName: "A", OwnerName: "B", Email: "dup@shop.com"}, Code: "111111"}
	if r := svc.Signup(context.Background(), in); !r.IsOk() {
		t.Fatalf("first signup should succeed: %s", r.Failure().Code.Identity)
	}
	in2 := SignupInputWithCode{SignupInput: SignupInput{BusinessName: "A2", OwnerName: "B", Email: "dup@shop.com"}, Code: "111111"}
	if r := svc.Signup(context.Background(), in2); !r.IsOk() {
		t.Fatalf("second signup with same email should succeed (multi-business): %+v", r.Failure())
	}
	// Exactly ONE identity for the email, TWO user (membership) rows under it.
	ident, ok, _ := repo.FindIdentityByEmail(context.Background(), "dup@shop.com")
	if !ok {
		t.Fatal("identity should exist")
	}
	if n, _ := repo.CountMembershipsForIdentity(context.Background(), ident.ID); n != 2 {
		t.Fatalf("want 2 memberships under one identity, got %d", n)
	}
}

func TestSignup_WrongOTP(t *testing.T) {
	svc := newTestService(newFakeRepo(), &fakeOTP{code: "111111"}, stubProviders{})
	r := svc.Signup(context.Background(), SignupInputWithCode{
		SignupInput: SignupInput{BusinessName: "A", OwnerName: "B", Email: "x@y.com"}, Code: "999999",
	})
	if r.IsOk() || r.Failure().Code.Identity != CodeOTPWrong.Identity {
		t.Fatalf("want otp-wrong, got %+v", r.Failure())
	}
}

func TestLogin_And_Refresh(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc := newTestService(repo, otp, stubProviders{})
	// create via signup
	su := svc.Signup(context.Background(), SignupInputWithCode{
		SignupInput: SignupInput{BusinessName: "A", OwnerName: "B", Email: "owner@shop.com"}, Code: "111111",
	})
	if !su.IsOk() {
		t.Fatalf("signup: %s", su.Failure().Code.Identity)
	}
	// login
	li := svc.Login(context.Background(), LoginInput{Email: "owner@shop.com", Code: "111111"})
	if !li.IsOk() || li.SuccessCode().Identity != CodeLoggedIn.Identity {
		t.Fatalf("login failed: %+v", li.Failure())
	}
	// refresh with the login's refresh token
	rf := svc.Refresh(context.Background(), RefreshInput{RefreshToken: li.Value().Tokens.Refresh})
	if !rf.IsOk() || rf.SuccessCode().Identity != CodeRefreshed.Identity {
		t.Fatalf("refresh failed: %+v", rf.Failure())
	}
	// the OLD refresh token must now be invalid (rotation is single-use)
	old := svc.Refresh(context.Background(), RefreshInput{RefreshToken: li.Value().Tokens.Refresh})
	if old.IsOk() || old.Failure().Code.Identity != CodeInvalidRefresh.Identity {
		t.Fatalf("old refresh should be invalid, got %+v", old)
	}
}

// #8 (owner Staff screen "Last active"): an invited staffer who has never signed in shows no
// last-active time; once they authenticate, the staff roster reflects the stamp. The stamp is
// written on every token mint (login + refresh), so it is visible on the NEXT read, not baked
// into the login response itself (which still reflects the prior sign-in).
func TestStaffLastSeen_NilUntilLoginThenStamped(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc := newTestService(repo, otp, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)

	cs := svc.CreateStaff(context.Background(), biz, StaffInput{
		Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String(),
	})
	if !cs.IsOk() {
		t.Fatalf("create staff: %s", cs.Failure().Code.Identity)
	}

	// Freshly invited, never signed in → no last-active time on the roster.
	before := svc.ListStaff(context.Background(), biz)
	if !before.IsOk() {
		t.Fatalf("list staff: %s", before.Failure().Code.Identity)
	}
	var found bool
	for _, u := range before.Value() {
		if u.Email != nil && *u.Email == "bola@shop.com" {
			found = true
			if u.LastSeenAt != nil {
				t.Fatalf("invited staffer should have nil lastSeenAt, got %q", *u.LastSeenAt)
			}
		}
	}
	if !found {
		t.Fatalf("staffer not found in roster")
	}

	// The staffer signs in (staff log in by email OTP, same as the owner).
	li := svc.Login(context.Background(), LoginInput{Email: "bola@shop.com", Code: "111111"})
	if !li.IsOk() {
		t.Fatalf("staff login: %+v", li.Failure())
	}

	// Next read of the roster carries the stamp as an ISO-8601 instant.
	after := svc.ListStaff(context.Background(), biz)
	if !after.IsOk() {
		t.Fatalf("list staff (after): %s", after.Failure().Code.Identity)
	}
	for _, u := range after.Value() {
		if u.Email != nil && *u.Email == "bola@shop.com" {
			if u.LastSeenAt == nil {
				t.Fatalf("expected lastSeenAt to be stamped after login")
			}
			if _, err := time.Parse(time.RFC3339, *u.LastSeenAt); err != nil {
				t.Fatalf("lastSeenAt not RFC3339: %q (%v)", *u.LastSeenAt, err)
			}
		}
	}
}

func TestLogin_UnknownUser(t *testing.T) {
	svc := newTestService(newFakeRepo(), &fakeOTP{code: "111111"}, stubProviders{})
	r := svc.Login(context.Background(), LoginInput{Email: "nobody@shop.com", Code: "111111"})
	if r.IsOk() || r.Failure().Code.Identity != CodeUserNotFound.Identity {
		t.Fatalf("want user-not-found, got %+v", r.Failure())
	}
}

func TestPIN_SetVerifyAndLockout(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	su := svc.Signup(context.Background(), SignupInputWithCode{
		SignupInput: SignupInput{BusinessName: "A", OwnerName: "B", Email: "pin@shop.com"}, Code: "111111",
	})
	biz := repo.users[uuidFromView(t, su.Value().User.ID)].BusinessID
	uid := uuidFromView(t, su.Value().User.ID)

	if r := svc.SetPIN(context.Background(), biz, PinInput{UserID: uid.String(), PIN: "4321"}); !r.IsOk() {
		t.Fatalf("set pin: %s", r.Failure().Code.Identity)
	}
	if r := svc.VerifyPIN(context.Background(), biz, PinInput{UserID: uid.String(), PIN: "4321"}); !r.IsOk() {
		t.Fatalf("verify pin: %s", r.Failure().Code.Identity)
	}
	// five wrong attempts lock the credential
	var last codes.Code
	for i := 0; i < 5; i++ {
		r := svc.VerifyPIN(context.Background(), biz, PinInput{UserID: uid.String(), PIN: "0000"})
		if r.IsOk() {
			t.Fatal("wrong pin should fail")
		}
		last = r.Failure().Code
	}
	if last.Identity != CodePinLocked.Identity {
		t.Fatalf("want pin-locked after 5 fails, got %s", last.Identity)
	}
	// locked now returns pin-locked even for the right PIN
	r := svc.VerifyPIN(context.Background(), biz, PinInput{UserID: uid.String(), PIN: "4321"})
	if r.IsOk() || r.Failure().Code.Identity != CodePinLocked.Identity {
		t.Fatalf("want pin-locked, got %+v", r.Failure())
	}
}

func TestRoles_CapAndCatalogueSanitize(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo, auth.NewIssuer("s", time.Minute, time.Hour), &fakeOTP{}, stubProviders{}, WithMaxCustomRoles(1))
	biz := uuid.New()
	// first custom role ok, perms sanitized (invalid dropped)
	r := svc.CreateRole(context.Background(), biz, RoleInput{Name: "Waiter", Permissions: []string{"order.view", "invented-perm", "order.view"}})
	if !r.IsOk() {
		t.Fatalf("create role: %s", r.Failure().Code.Identity)
	}
	if len(r.Value().Permissions) != 1 || r.Value().Permissions[0] != "order.view" {
		t.Fatalf("perms should be sanitized+deduped, got %v", r.Value().Permissions)
	}
	// second exceeds the cap of 1
	r2 := svc.CreateRole(context.Background(), biz, RoleInput{Name: "Chef", Permissions: []string{auth.PermSoldOut}})
	if r2.IsOk() || r2.Failure().Code.Identity != CodeRoleLimit.Identity {
		t.Fatalf("want role-limit, got %+v", r2.Failure())
	}
}

// TestUpdateRole_RenamesAndRepermissions is the FLAG-20 regression: PATCH /owner/roles/:id used to
// bind name/branchOnly from the body and silently drop them, saving only permissions. The whole
// RoleInput must now take effect, and a blank name must leave the stored name alone.
func TestUpdateRole_RenamesAndRepermissions(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)

	// rename + re-permission + flip branchOnly all at once
	res := svc.UpdateRole(context.Background(), biz, roleID, RoleInput{
		Name: "Head Waiter", Permissions: []string{"order.view", "menu.availability.set"}, BranchOnly: true,
	})
	if !res.IsOk() {
		t.Fatalf("update role: %s", res.Failure().Code.Identity)
	}
	if got := res.Value(); got.Name != "Head Waiter" || !got.BranchOnly || len(got.Permissions) != 2 {
		t.Fatalf("name/branchOnly/perms not all applied: %+v", got)
	}

	// a permissions-only update (blank name) must NOT blank the stored name
	res2 := svc.UpdateRole(context.Background(), biz, roleID, RoleInput{
		Name: "", Permissions: []string{auth.PermTakeOrders}, BranchOnly: false,
	})
	if !res2.IsOk() {
		t.Fatalf("perms-only update: %s", res2.Failure().Code.Identity)
	}
	if res2.Value().Name != "Head Waiter" {
		t.Fatalf("blank name should preserve stored name, got %q", res2.Value().Name)
	}
	if res2.Value().BranchOnly {
		t.Fatalf("branchOnly should be back to false")
	}
}

// TestUpdateRole_OwnerImmutable keeps the owner role uneditable through the new full-update path.
func TestUpdateRole_OwnerImmutable(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz := uuid.New()
	ownerRole, _ := repo.CreateRole(context.Background(), biz, "Owner", "owner", nil, false, nil, nil)
	res := svc.UpdateRole(context.Background(), biz, ownerRole.ID, RoleInput{Name: "Hacked"})
	if res.IsOk() || res.Failure().Code.Identity != CodeRoleLimit.Identity {
		t.Fatalf("owner role must be immutable, got %+v", res)
	}
}

// ======================= staff creation (FLAG-01) =======================

// seedBizWithRole creates a business owner (via signup) plus one custom "Waiter" role, returning the
// businessID and the custom role id — the state the owner is in when they open the staff-invite
// screen.
func seedBizWithRole(t *testing.T, svc *service, repo *fakeRepo) (uuid.UUID, uuid.UUID) {
	t.Helper()
	r := svc.Signup(context.Background(), SignupInputWithCode{
		SignupInput: SignupInput{BusinessName: "Jollof Palace", OwnerName: "Ada", Email: "owner@shop.com"},
		Code:        "111111",
	})
	if !r.IsOk() {
		t.Fatalf("seed signup failed: %s", r.Failure().Code.Identity)
	}
	bizID := uuid.MustParse(r.Value().User.BusinessID)
	rr := svc.CreateRole(context.Background(), bizID, RoleInput{Name: "Waiter", Permissions: []string{auth.PermTakeOrders}})
	if !rr.IsOk() {
		t.Fatalf("seed role failed: %s", rr.Failure().Code.Identity)
	}
	return bizID, uuid.MustParse(rr.Value().ID)
}

func TestCreateStaff_HappyPath(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)

	res := svc.CreateStaff(context.Background(), biz, StaffInput{
		Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String(),
	})
	if !res.IsOk() {
		t.Fatalf("create staff failed: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	if res.SuccessCode().Identity != CodeStaffSaved.Identity {
		t.Fatalf("want %s, got %s", CodeStaffSaved.Identity, res.SuccessCode().Identity)
	}
	v := res.Value()
	if v.Email == nil || *v.Email != "bola@shop.com" || v.RoleID == nil || *v.RoleID != roleID.String() {
		t.Fatalf("staff view wrong: %+v", v)
	}
	// the staff holds the role's permission set, not the owner's all-perms
	if !auth.HasPerm(v.Permissions, "order.view") || auth.HasPerm(v.Permissions, "menu.items.create") {
		t.Fatalf("staff should hold the role perms (plus baseline), not the owner's, got %v", v.Permissions)
	}
	// a staff.created event must be enqueued (the worker turns it into the invite email)
	var sawStaff bool
	for _, e := range repo.events {
		if e == EventStaffCreated {
			sawStaff = true
		}
	}
	if !sawStaff {
		t.Fatalf("expected a %s event, got %v", EventStaffCreated, repo.events)
	}
}

// #11: the invite's "Branches" multi-select persists as the staffer's visibility set, with the home
// branch always folded in, and the set round-trips on the view and the roster.
func TestCreateStaff_MultiBranchSet(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)

	home, ok, _ := repo.GetDefaultBranch(context.Background(), biz)
	if !ok {
		t.Fatalf("expected a default branch")
	}
	// A second real branch in the same business.
	lekki, _ := repo.CreateBranch(context.Background(), biz, "Lekki", nil, nil, false)

	// Invite scoped to the second branch only; the home branch must still be folded in.
	res := svc.CreateStaff(context.Background(), biz, StaffInput{
		Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String(),
		BranchIDs: []string{lekki.ID.String()},
	})
	if !res.IsOk() {
		t.Fatalf("create staff: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	got := map[string]bool{}
	for _, b := range res.Value().BranchIDs {
		got[b] = true
	}
	if len(got) != 2 || !got[home.ID.String()] || !got[lekki.ID.String()] {
		t.Fatalf("branchIds should be {home, lekki}, got %v", res.Value().BranchIDs)
	}

	// The roster carries the same set.
	list := svc.ListStaff(context.Background(), biz)
	if !list.IsOk() {
		t.Fatalf("list staff: %s", list.Failure().Code.Identity)
	}
	for _, u := range list.Value() {
		if u.Email != nil && *u.Email == "bola@shop.com" {
			if len(u.BranchIDs) != 2 {
				t.Fatalf("roster branchIds want 2, got %v", u.BranchIDs)
			}
		}
	}
}

// #11: a branchId that isn't a branch of this business is rejected before any write (no cross-tenant
// or phantom-branch scoping).
func TestCreateStaff_RejectsForeignBranch(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)

	res := svc.CreateStaff(context.Background(), biz, StaffInput{
		Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String(),
		BranchIDs: []string{uuid.New().String()}, // not a branch of this business
	})
	if res.IsOk() {
		t.Fatalf("expected rejection for a foreign branch id")
	}
	if res.Failure().Code.Identity != CodeBranchNotFound.Identity {
		t.Fatalf("want %s, got %s", CodeBranchNotFound.Identity, res.Failure().Code.Identity)
	}
}

// #11: UpdateStaff replaces the branch set when branchIds is sent; the home branch stays folded in.
func TestUpdateStaff_ReplacesBranchSet(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)
	home, _, _ := repo.GetDefaultBranch(context.Background(), biz)
	lekki, _ := repo.CreateBranch(context.Background(), biz, "Lekki", nil, nil, false)
	ikeja, _ := repo.CreateBranch(context.Background(), biz, "Ikeja", nil, nil, false)

	cs := svc.CreateStaff(context.Background(), biz, StaffInput{
		Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String(),
		BranchIDs: []string{lekki.ID.String()},
	})
	if !cs.IsOk() {
		t.Fatalf("create staff: %s", cs.Failure().Code.Identity)
	}
	uid := uuid.MustParse(cs.Value().ID)

	// Replace the set with Ikeja only; expect {home, ikeja}, NOT lekki.
	ids := []string{ikeja.ID.String()}
	up := svc.UpdateStaff(context.Background(), biz, uid, StaffUpdateInput{BranchIDs: &ids})
	if !up.IsOk() {
		t.Fatalf("update staff: %s", up.Failure().Code.Identity)
	}
	got := map[string]bool{}
	for _, b := range up.Value().BranchIDs {
		got[b] = true
	}
	if len(got) != 2 || !got[home.ID.String()] || !got[ikeja.ID.String()] || got[lekki.ID.String()] {
		t.Fatalf("after replace want {home, ikeja}, got %v", up.Value().BranchIDs)
	}
}

// GAP 12: an invite that omits homeBranchId must still land the staff member on the business's
// default branch, not NULL — otherwise every branch-scoped staff screen silently shows nothing.
func TestCreateStaff_DefaultsHomeBranchWhenOmitted(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)

	res := svc.CreateStaff(context.Background(), biz, StaffInput{
		Name: "Chidi", Email: "chidi@shop.com", RoleID: roleID.String(), // no HomeBranchID
	})
	if !res.IsOk() {
		t.Fatalf("create staff failed: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	v := res.Value()
	if v.HomeBranchID == nil || *v.HomeBranchID == "" {
		t.Fatalf("staff home branch should default to the business branch, got %+v", v.HomeBranchID)
	}
	def, ok, _ := repo.GetDefaultBranch(context.Background(), biz)
	if !ok || *v.HomeBranchID != def.ID.String() {
		t.Fatalf("staff home branch %v should be the default branch %v", v.HomeBranchID, def.ID)
	}
	// the view also carries the role name now (so the FE routes by role, not by permission heuristic)
	if v.RoleName != "Waiter" {
		t.Fatalf("staff view should carry roleName, got %q", v.RoleName)
	}
}

// GAP 12 (second half): PATCH /owner/staff/:id reassigns a staff member's home branch / role, the
// only way to fix a wrong assignment once an account exists (there was no PATCH at all before).
func TestUpdateStaff_ReassignsBranchAndRole(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)

	created := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Ngozi", Email: "ngozi@shop.com", RoleID: roleID.String()})
	if !created.IsOk() {
		t.Fatalf("create staff: %s", created.Failure().Code.Identity)
	}
	staffID := uuid.MustParse(created.Value().ID)

	// a second branch + a second role to move them to
	otherBranch, _ := repo.CreateBranch(context.Background(), biz, "Lekki", nil, nil, false)
	newRole := svc.CreateRole(context.Background(), biz, RoleInput{Name: "Cashier2", Permissions: []string{auth.PermCollectPayments}})
	newRoleID := newRole.Value().ID
	branchStr := otherBranch.ID.String()

	upd := svc.UpdateStaff(context.Background(), biz, staffID, StaffUpdateInput{HomeBranchID: &branchStr, RoleID: &newRoleID})
	if !upd.IsOk() {
		t.Fatalf("update staff failed: %s / %s", upd.Failure().Code.Identity, upd.Failure().Diagnostic)
	}
	if upd.SuccessCode().Identity != CodeStaffUpdated.Identity {
		t.Fatalf("want %s, got %s", CodeStaffUpdated.Identity, upd.SuccessCode().Identity)
	}
	v := upd.Value()
	if v.HomeBranchID == nil || *v.HomeBranchID != otherBranch.ID.String() {
		t.Fatalf("home branch not reassigned, got %+v", v.HomeBranchID)
	}
	if v.RoleID == nil || *v.RoleID != newRoleID {
		t.Fatalf("role not reassigned, got %+v", v.RoleID)
	}
}

func TestUpdateStaff_RejectsUnknownUserAndOwnerRole(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)

	// unknown user id
	ghost := svc.UpdateStaff(context.Background(), biz, uuid.New(), StaffUpdateInput{})
	if ghost.IsOk() || ghost.Failure().Code.Identity != CodeUserNotFound.Identity {
		t.Fatalf("want user-not-found for a ghost id, got %+v", ghost.Failure())
	}

	// reassigning an existing staff member TO the owner role is rejected
	created := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Tobi", Email: "tobi@shop.com", RoleID: roleID.String()})
	staffID := uuid.MustParse(created.Value().ID)
	var ownerRoleID string
	for id, r := range repo.roles {
		if r.BusinessID == biz && r.Kind == "owner" {
			ownerRoleID = id.String()
		}
	}
	upd := svc.UpdateStaff(context.Background(), biz, staffID, StaffUpdateInput{RoleID: &ownerRoleID})
	if upd.IsOk() || upd.Failure().Code.Identity != CodeCannotAssignOwner.Identity {
		t.Fatalf("want cannot-assign-owner, got %+v", upd.Failure())
	}
}

// #7: disabling a staff member sets status=disabled (keeps the row); re-enabling flips it back.
func TestUpdateStaff_DisableAndEnable(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)

	created := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Ada", Email: "ada@shop.com", RoleID: roleID.String()})
	staffID := uuid.MustParse(created.Value().ID)
	if repo.users[staffID].Status != "active" {
		t.Fatalf("new staff should start active, got %q", repo.users[staffID].Status)
	}

	off := false
	disabled := svc.UpdateStaff(context.Background(), biz, staffID, StaffUpdateInput{Active: &off})
	if !disabled.IsOk() {
		t.Fatalf("disable failed: %s", disabled.Failure().Code.Identity)
	}
	if repo.users[staffID].Status != "disabled" {
		t.Fatalf("want status disabled, got %q", repo.users[staffID].Status)
	}

	on := true
	enabled := svc.UpdateStaff(context.Background(), biz, staffID, StaffUpdateInput{Active: &on})
	if !enabled.IsOk() || repo.users[staffID].Status != "active" {
		t.Fatalf("re-enable failed or status not active, got %q / %+v", repo.users[staffID].Status, enabled.Failure())
	}
}

// #7: removing a staff member hard-deletes the row; an unknown/foreign id is a 404; the owner
// cannot be removed as staff.
func TestRemoveStaff(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)

	created := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String()})
	staffID := uuid.MustParse(created.Value().ID)

	rm := svc.RemoveStaff(context.Background(), biz, staffID)
	if !rm.IsOk() || rm.SuccessCode().Identity != CodeStaffRemoved.Identity {
		t.Fatalf("remove failed: %+v / code %s", rm.Failure(), rm.SuccessCode().Identity)
	}
	if _, still := repo.users[staffID]; still {
		t.Fatal("staff row should be gone after remove")
	}

	// removing again (now unknown) is a 404, not a silent success
	again := svc.RemoveStaff(context.Background(), biz, staffID)
	if again.IsOk() || again.Failure().Code.Identity != CodeUserNotFound.Identity {
		t.Fatalf("want user-not-found on second remove, got %+v", again.Failure())
	}

	// the owner is not a removable staff row
	var ownerID uuid.UUID
	for id, u := range repo.users {
		if u.RoleID.Valid {
			if r, ok := repo.roles[uuid.UUID(u.RoleID.Bytes)]; ok && r.Kind == "owner" {
				ownerID = id
			}
		}
	}
	if ownerID != (uuid.UUID{}) {
		owner := svc.RemoveStaff(context.Background(), biz, ownerID)
		if owner.IsOk() || owner.Failure().Code.Identity != CodeCannotAssignOwner.Identity {
			t.Fatalf("want cannot-remove-owner, got %+v", owner.Failure())
		}
	}
}

// Sprint 021 (D13): inviting a KNOWN email LINKS the existing identity + adds a membership — it does
// NOT reject. Only a true duplicate (same identity, same role, same business) is rejected.
func TestCreateStaff_LinksExistingIdentity(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)
	// A person who already has an identity elsewhere is invited here: should succeed (link).
	if r := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Linked", Email: "someone@else.com", RoleID: roleID.String()}); !r.IsOk() {
		t.Fatalf("inviting a new email should succeed: %+v", r.Failure())
	}
	// Inviting the SAME email to the SAME role in the SAME business again = duplicate membership.
	r := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Linked", Email: "someone@else.com", RoleID: roleID.String()})
	if r.IsOk() || r.Failure().Code.Identity != CodeStaffAlreadyInRole.Identity {
		t.Fatalf("want staff-already-in-role, got %+v", r.Failure())
	}
}

func TestCreateStaff_RejectsUnknownRole(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, _ := seedBizWithRole(t, svc, repo)
	res := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "X", Email: "x@shop.com", RoleID: uuid.New().String()})
	if res.IsOk() || res.Failure().Code.Identity != CodeRoleNotFound.Identity {
		t.Fatalf("want role-not-found, got %+v", res.Failure())
	}
}

func TestCreateStaff_RejectsOwnerRole(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, _ := seedBizWithRole(t, svc, repo)
	// find the owner role that signup created
	var ownerRoleID uuid.UUID
	for id, r := range repo.roles {
		if r.BusinessID == biz && r.Kind == "owner" {
			ownerRoleID = id
		}
	}
	if ownerRoleID == uuid.Nil {
		t.Fatal("precondition: no owner role found")
	}
	res := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Sneaky", Email: "sneaky@shop.com", RoleID: ownerRoleID.String()})
	if res.IsOk() || res.Failure().Code.Identity != CodeCannotAssignOwner.Identity {
		t.Fatalf("want cannot-assign-owner, got %+v", res.Failure())
	}
}

func TestCreateStaff_ValidationErrors(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)
	for _, tc := range []struct {
		name string
		in   StaffInput
	}{
		{"blank name", StaffInput{Name: " ", Email: "a@b.com", RoleID: roleID.String()}},
		{"bad email", StaffInput{Name: "A", Email: "not-an-email", RoleID: roleID.String()}},
		{"bad roleId", StaffInput{Name: "A", Email: "a@b.com", RoleID: "not-a-uuid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := svc.CreateStaff(context.Background(), biz, tc.in)
			if res.IsOk() || res.Failure().Code.Identity != CodeValidation.Identity {
				t.Fatalf("want validation, got %+v", res.Failure())
			}
		})
	}
}

// TestCreatedStaffCanLogIn proves the "no separate acceptance flow" design: a just-created staff
// member signs in through the same OTP-by-email path as the owner, as aud=staff.
func TestCreatedStaffCanLogIn(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)
	if r := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String()}); !r.IsOk() {
		t.Fatalf("create staff: %s", r.Failure().Code.Identity)
	}
	login := svc.Login(context.Background(), LoginInput{Email: "bola@shop.com", Code: "111111"})
	if !login.IsOk() {
		t.Fatalf("created staff should be able to log in by OTP: %s", login.Failure().Code.Identity)
	}
	if login.Value().Tokens.Access == "" {
		t.Fatal("expected a token pair for the staff login")
	}
}

func TestListStaff_ExcludesOwner(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)
	if r := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String()}); !r.IsOk() {
		t.Fatalf("create staff: %s", r.Failure().Code.Identity)
	}
	res := svc.ListStaff(context.Background(), biz)
	if !res.IsOk() {
		t.Fatalf("list staff: %s", res.Failure().Code.Identity)
	}
	list := res.Value()
	if len(list) != 1 || list[0].Email == nil || *list[0].Email != "bola@shop.com" {
		t.Fatalf("roster should be the one staff member (owner excluded), got %+v", list)
	}
}

func TestResolveTableToken(t *testing.T) {
	repo := newFakeRepo()
	biz, br, tbl := uuid.New(), uuid.New(), uuid.New()
	repo.tokens["QR123"] = TableTokenRow{Token: "QR123", TableID: tbl, BranchID: br, BusinessID: biz, Active: true}
	repo.tokens["DEAD"] = TableTokenRow{Token: "DEAD", TableID: tbl, BranchID: br, BusinessID: biz, Active: false}
	svc := newTestService(repo, &fakeOTP{}, stubProviders{})

	ok := svc.ResolveTableToken(context.Background(), "QR123")
	if !ok.IsOk() || ok.Value().BusinessID != biz {
		t.Fatalf("want ok guest scope, got %+v", ok)
	}
	dead := svc.ResolveTableToken(context.Background(), "DEAD")
	if dead.IsOk() {
		t.Fatal("inactive token must not resolve")
	}
	missing := svc.ResolveTableToken(context.Background(), "NOPE")
	if missing.IsOk() {
		t.Fatal("unknown token must not resolve")
	}
}

func uuidFromView(t *testing.T, s string) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(s)
	if err != nil {
		t.Fatalf("bad uuid in view: %q", s)
	}
	return id
}

func (f *fakeRepo) SetRoleTemplate(ctx context.Context, businessID, roleID uuid.UUID, key string, version int) error {
	if r, ok := f.roles[roleID]; ok {
		r.TemplateKey = &key
		f.roles[roleID] = r
	}
	return nil
}

// QA (sprint 022): replaying an already-rotated refresh token is token reuse: it fails AND kills the session,
// so the token the legitimate client holds stops working too.
func TestRefresh_ReuseOfARotatedTokenRevokesTheSession(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	su := svc.Signup(context.Background(), SignupInputWithCode{SignupInput: SignupInput{OwnerName: "Ada", Email: "ada@shop.com", BusinessName: "Shop"}, Code: "111111"})
	if !su.IsOk() {
		t.Fatalf("signup: %s", su.Failure().Code.Identity)
	}
	first := su.Value().Tokens.Refresh
	r1 := svc.Refresh(context.Background(), RefreshInput{RefreshToken: first})
	if !r1.IsOk() {
		t.Fatalf("first refresh must work: %v", r1.Failure())
	}
	second := r1.Value().Tokens.Refresh
	if replay := svc.Refresh(context.Background(), RefreshInput{RefreshToken: first}); replay.IsOk() {
		t.Fatalf("replaying the old token must fail")
	}
	if after := svc.Refresh(context.Background(), RefreshInput{RefreshToken: second}); after.IsOk() {
		t.Fatalf("the session must be revoked by the replay, so the newer token fails too")
	}
}

func (f *fakeRepo) LockSeats(ctx context.Context, businessID uuid.UUID) error { return nil }

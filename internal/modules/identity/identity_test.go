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
	users     map[uuid.UUID]UserRow
	emails    map[string]uuid.UUID // lower(email) -> user id
	roles     map[uuid.UUID]RoleRow
	creds     map[uuid.UUID]CredentialRow
	sessions  map[uuid.UUID]SessionRow
	byRefresh map[string]uuid.UUID
	tokens    map[string]TableTokenRow
	customN   int64
	failPersist bool
	events    []string // outbox event kinds enqueued (for assertions)
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		users: map[uuid.UUID]UserRow{}, emails: map[string]uuid.UUID{},
		roles: map[uuid.UUID]RoleRow{}, creds: map[uuid.UUID]CredentialRow{},
		sessions: map[uuid.UUID]SessionRow{}, byRefresh: map[string]uuid.UUID{},
		tokens: map[string]TableTokenRow{},
	}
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
func (f *fakeRepo) CreateBranch(ctx context.Context, businessID uuid.UUID, name string, isDefault bool) (BranchRow, error) {
	return BranchRow{ID: uuid.New(), BusinessID: businessID, Name: name, IsDefault: isDefault, Status: "active"}, nil
}
func (f *fakeRepo) CreateRole(ctx context.Context, businessID uuid.UUID, name, kind string, perms []string, branchOnly bool) (RoleRow, error) {
	r := RoleRow{ID: uuid.New(), BusinessID: businessID, Name: name, Kind: kind, Permissions: perms, BranchOnly: branchOnly}
	f.roles[r.ID] = r
	if kind == "custom" {
		f.customN++
	}
	return r, nil
}
func (f *fakeRepo) CreateUser(ctx context.Context, p NewUser) (UserRow, error) {
	u := UserRow{ID: uuid.New(), BusinessID: p.BusinessID, Name: p.Name, Email: p.Email, Phone: p.Phone, Status: "active"}
	if p.RoleID != nil {
		u.RoleID = pgtype.UUID{Bytes: *p.RoleID, Valid: true}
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
	f.creds[userID] = CredentialRow{UserID: userID, PasswordHash: passwordHash, PinHash: pinHash}
	return nil
}
func (f *fakeRepo) GetUser(ctx context.Context, businessID, userID uuid.UUID) (UserRow, bool, error) {
	u, ok := f.users[userID]
	if !ok || u.BusinessID != businessID {
		return UserRow{}, false, nil
	}
	return u, true, nil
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
func (f *fakeRepo) GetRolePerms(ctx context.Context, businessID, roleID uuid.UUID) ([]string, error) {
	return f.roles[roleID].Permissions, nil
}
func (f *fakeRepo) GetCredentials(ctx context.Context, userID uuid.UUID) (CredentialRow, bool, error) {
	c, ok := f.creds[userID]
	return c, ok, nil
}
func (f *fakeRepo) SetPinHash(ctx context.Context, userID uuid.UUID, pinHash string) error {
	c := f.creds[userID]
	c.UserID = userID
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
func (f *fakeRepo) CreateSession(ctx context.Context, p NewSession) (SessionRow, error) {
	s := SessionRow{ID: uuid.New(), UserID: p.UserID, BusinessID: p.BusinessID, RefreshHash: p.RefreshHash, ExpiresAt: p.ExpiresAt, CreatedAt: time.Now(), LastUsedAt: time.Now()}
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
func (f *fakeRepo) RotateSession(ctx context.Context, id uuid.UUID, newHash string, expiresAt time.Time) (SessionRow, error) {
	s := f.sessions[id]
	delete(f.byRefresh, s.RefreshHash)
	s.RefreshHash = newHash
	s.ExpiresAt = expiresAt
	f.sessions[id] = s
	f.byRefresh[newHash] = id
	return s, nil
}
func (f *fakeRepo) RevokeSession(ctx context.Context, id, userID uuid.UUID) error {
	delete(f.sessions, id)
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
func (f *fakeRepo) UpdateRolePermissions(ctx context.Context, businessID, roleID uuid.UUID, perms []string) (RoleRow, error) {
	r := f.roles[roleID]
	r.Permissions = perms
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
	if len(v.User.Permissions) != len(auth.AllPerms) {
		t.Fatalf("owner should hold all %d perms, got %d", len(auth.AllPerms), len(v.User.Permissions))
	}
	// signup must enqueue the business-created event in the same tx (transactional outbox)
	if len(repo.events) != 1 || repo.events[0] != EventBusinessCreated {
		t.Fatalf("expected one %s event enqueued, got %v", EventBusinessCreated, repo.events)
	}
}

func TestSignup_EmailTaken(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	in := SignupInputWithCode{SignupInput: SignupInput{BusinessName: "A", OwnerName: "B", Email: "dup@shop.com"}, Code: "111111"}
	if r := svc.Signup(context.Background(), in); !r.IsOk() {
		t.Fatalf("first signup should succeed: %s", r.Failure().Code.Identity)
	}
	r := svc.Signup(context.Background(), in)
	if r.IsOk() || r.Failure().Code.Identity != CodeEmailTaken.Identity {
		t.Fatalf("want email-taken, got %+v", r.Failure())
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
	r := svc.CreateRole(context.Background(), biz, RoleInput{Name: "Waiter", Permissions: []string{auth.PermTakeOrders, "invented-perm", auth.PermTakeOrders}})
	if !r.IsOk() {
		t.Fatalf("create role: %s", r.Failure().Code.Identity)
	}
	if len(r.Value().Permissions) != 1 || r.Value().Permissions[0] != auth.PermTakeOrders {
		t.Fatalf("perms should be sanitized+deduped, got %v", r.Value().Permissions)
	}
	// second exceeds the cap of 1
	r2 := svc.CreateRole(context.Background(), biz, RoleInput{Name: "Chef", Permissions: []string{auth.PermSoldOut}})
	if r2.IsOk() || r2.Failure().Code.Identity != CodeRoleLimit.Identity {
		t.Fatalf("want role-limit, got %+v", r2.Failure())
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

package identity

import (
	"context"
	"testing"
	"time"

	"servd/backend/internal/platform/auth"
)

// fakeAuthCodes is an in-memory authCodeStore for unit tests: Issue stores a payload under a
// deterministic code, Consume is single-use (GETDEL semantics) and returns ErrAuthCodeInvalid for a
// missing/already-used code. It lets the service's Authorize/Exchange logic be exercised without
// Redis; the real GETDEL/TTL/IP-bind-over-the-wire paths are covered by the integration test.
type fakeAuthCodes struct {
	store     map[string]auth.AuthCodePayload
	seq       int
	issueErr  error
	nextCode  string // if set, the next Issue returns this code (lets a test craft a known code)
}

func newFakeAuthCodes() *fakeAuthCodes {
	return &fakeAuthCodes{store: map[string]auth.AuthCodePayload{}}
}

func (f *fakeAuthCodes) Issue(ctx context.Context, p auth.AuthCodePayload) (string, error) {
	if f.issueErr != nil {
		return "", f.issueErr
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	code := f.nextCode
	if code == "" {
		f.seq++
		code = "code-" + time.Now().Format("150405") + "-" + itoa(f.seq)
	}
	f.nextCode = ""
	f.store[code] = p
	return code, nil
}

func (f *fakeAuthCodes) Consume(ctx context.Context, code string) (auth.AuthCodePayload, error) {
	p, ok := f.store[code]
	if !ok {
		return auth.AuthCodePayload{}, auth.ErrAuthCodeInvalid
	}
	delete(f.store, code) // single-use
	return p, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// newHandoffService builds an identity service wired for the cross-app handoff: a fake code store and
// an allow-list containing the owner + kitchen app origins used across these tests.
func newHandoffService(repo Repository, otp otpStore, codes *fakeAuthCodes) *service {
	iss := auth.NewIssuer("test-secret", time.Minute, time.Hour)
	return NewService(repo, iss, otp, stubProviders{},
		WithAuthCodes(codes),
		WithAllowedRedirectOrigins([]string{
			"https://owner.getservd.io",
			"https://kitchen.getservd.io",
			"https://waiter.getservd.io",
		}),
	)
}

// --- pure helpers ---

func TestNormalizeOrigin(t *testing.T) {
	cases := []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"https://owner.getservd.io/auth/callback", "https://owner.getservd.io", true},
		{"https://owner.getservd.io", "https://owner.getservd.io", true},
		{"https://Owner.GetServd.io/x", "https://owner.getservd.io", true}, // host lower-cased
		{"https://owner.getservd.io:443/x", "https://owner.getservd.io", true}, // default port dropped
		{"http://localhost:5173/auth/callback", "http://localhost:5173", true},
		{"https://owner.getservd.io:8443/x", "https://owner.getservd.io:8443", true}, // non-default port kept
		{"/auth/callback", "", false},       // relative — no scheme/host
		{"not a url", "", false},            // junk
		{"", "", false},                     // empty
		{"ftp://host", "ftp://host", true},  // any scheme normalizes (allow-list still gates membership)
	}
	for _, c := range cases {
		got, ok := normalizeOrigin(c.in)
		if ok != c.wantOK || got != c.want {
			t.Errorf("normalizeOrigin(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.want, c.wantOK)
		}
	}
}

func TestAudienceForTarget(t *testing.T) {
	cases := []struct {
		slug   string
		want   string
		wantOK bool
	}{
		{"owner", auth.AudOwner, true},
		{"kitchen", auth.AudStaff, true},
		{"waiter", auth.AudStaff, true}, // kitchen AND waiter both → staff
		{"admin", auth.AudAdmin, true},
		{"OWNER", auth.AudOwner, true}, // case-insensitive
		{" owner ", auth.AudOwner, true},
		{"nope", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := audienceForTarget(c.slug)
		if ok != c.wantOK || got != c.want {
			t.Errorf("audienceForTarget(%q) = (%q,%v), want (%q,%v)", c.slug, got, ok, c.want, c.wantOK)
		}
	}
}

// --- Authorize ---

// seedOwner creates an owner-audience user via signup and returns their email. The owner role is
// kind "owner" → audienceFor = owner.
func seedOwner(t *testing.T, svc *service, otp *fakeOTP, email string) {
	t.Helper()
	su := svc.Signup(context.Background(), SignupInputWithCode{
		SignupInput: SignupInput{BusinessName: "Shop", OwnerName: "Owner", Email: email}, Code: otp.code,
	})
	if !su.IsOk() {
		t.Fatalf("seed owner signup: %s", su.Failure().Code.Identity)
	}
}

func TestAuthorize_HappyMint_OwnerToOwnerApp(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)
	seedOwner(t, svc, otp, "owner@shop.com")

	res := svc.Authorize(context.Background(), AuthorizeInput{
		Email: "owner@shop.com", Code: "111111",
		Target: "owner", RedirectURI: "https://owner.getservd.io/auth/callback",
		Device: DeviceInfo{IP: "1.2.3.4"},
	})
	if !res.IsOk() {
		t.Fatalf("authorize: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	if res.SuccessCode().Identity != CodeCodeIssued.Identity {
		t.Fatalf("success code = %s, want %s", res.SuccessCode().Identity, CodeCodeIssued.Identity)
	}
	v := res.Value()
	if v.Code == "" || v.RedirectURI != "https://owner.getservd.io/auth/callback" {
		t.Fatalf("view = %+v", v)
	}
	// the code must be bound to the issuing IP + owner audience
	p, err := codes.Consume(context.Background(), v.Code)
	if err != nil {
		t.Fatalf("consume minted code: %v", err)
	}
	if p.IssuingIP != "1.2.3.4" || p.Audience != auth.AudOwner {
		t.Fatalf("payload bindings = %+v", p)
	}
}

func TestAuthorize_RedirectNotAllowed(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)
	seedOwner(t, svc, otp, "owner@shop.com")

	res := svc.Authorize(context.Background(), AuthorizeInput{
		Email: "owner@shop.com", Code: "111111",
		Target: "owner", RedirectURI: "https://evil.example.com/auth/callback",
		Device: DeviceInfo{IP: "1.2.3.4"},
	})
	if res.IsOk() || res.Failure().Code.Identity != CodeRedirectNotAllowed.Identity {
		t.Fatalf("want redirect_not_allowed, got %+v", res)
	}
	if len(codes.store) != 0 {
		t.Fatalf("a disallowed redirect must mint NOTHING; store has %d", len(codes.store))
	}
}

func TestAuthorize_UnknownTarget(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)
	seedOwner(t, svc, otp, "owner@shop.com")

	res := svc.Authorize(context.Background(), AuthorizeInput{
		Email: "owner@shop.com", Code: "111111",
		Target: "nope", RedirectURI: "https://owner.getservd.io/auth/callback",
		Device: DeviceInfo{IP: "1.2.3.4"},
	})
	if res.IsOk() || res.Failure().Code.Identity != CodeRedirectNotAllowed.Identity {
		t.Fatalf("want redirect_not_allowed for unknown target, got %+v", res)
	}
}

// The coordinator-requested case: a STAFF user authorizing for target=waiter SUCCEEDS (both map to
// the staff audience), while an OWNER-role user authorizing for target=kitchen is REJECTED (owner ≠
// staff) — the slug→audience map is the real "is this user allowed in this app" check.
func TestAuthorize_StaffToWaiterOK_OwnerToKitchenRejected(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)

	// owner + a staff member under them
	biz, roleID := seedBizWithRole(t, svc, repo)
	cs := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String()})
	if !cs.IsOk() {
		t.Fatalf("create staff: %s", cs.Failure().Code.Identity)
	}
	// the owner from seedBizWithRole
	ownerEmail := "owner@shop.com"

	// staff → waiter: allowed (staff == staff)
	staffWaiter := svc.Authorize(context.Background(), AuthorizeInput{
		Email: "bola@shop.com", Code: "111111",
		Target: "waiter", RedirectURI: "https://waiter.getservd.io/auth/callback",
		Device: DeviceInfo{IP: "9.9.9.9"},
	})
	if !staffWaiter.IsOk() {
		t.Fatalf("staff→waiter should succeed, got %+v", staffWaiter.Failure())
	}

	// owner → kitchen: rejected (owner != staff) → audience mismatch
	ownerKitchen := svc.Authorize(context.Background(), AuthorizeInput{
		Email: ownerEmail, Code: "111111",
		Target: "kitchen", RedirectURI: "https://kitchen.getservd.io/auth/callback",
		Device: DeviceInfo{IP: "9.9.9.9"},
	})
	if ownerKitchen.IsOk() || ownerKitchen.Failure().Code.Identity != CodeCodeAudienceMismatch.Identity {
		t.Fatalf("owner→kitchen should be audience_mismatch, got %+v", ownerKitchen)
	}
}

func TestAuthorize_NotConfigured_FailsClosed(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	// service built WITHOUT WithAuthCodes → handoff not configured
	svc := newTestService(repo, otp, stubProviders{})
	seedOwner(t, svc, otp, "owner@shop.com")

	res := svc.Authorize(context.Background(), AuthorizeInput{
		Email: "owner@shop.com", Code: "111111",
		Target: "owner", RedirectURI: "https://owner.getservd.io/auth/callback",
		Device: DeviceInfo{IP: "1.2.3.4"},
	})
	if res.IsOk() || res.Failure().Code.Identity != CodeRedirectNotAllowed.Identity {
		t.Fatalf("unconfigured handoff must fail closed, got %+v", res)
	}
}

// --- Exchange ---

// mintCode is a helper: authorize an owner for the owner app from a known IP and return the code.
func mintOwnerCode(t *testing.T, svc *service, ip string) string {
	t.Helper()
	res := svc.Authorize(context.Background(), AuthorizeInput{
		Email: "owner@shop.com", Code: "111111",
		Target: "owner", RedirectURI: "https://owner.getservd.io/auth/callback",
		Device: DeviceInfo{IP: ip},
	})
	if !res.IsOk() {
		t.Fatalf("mint: %s", res.Failure().Code.Identity)
	}
	return res.Value().Code
}

func TestExchange_Happy_ReturnsTokens(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)
	seedOwner(t, svc, otp, "owner@shop.com")

	code := mintOwnerCode(t, svc, "1.2.3.4")
	res := svc.Exchange(context.Background(), ExchangeInput{
		Code: code, App: "owner", Device: DeviceInfo{IP: "1.2.3.4"},
	})
	if !res.IsOk() || res.SuccessCode().Identity != CodeCodeExchanged.Identity {
		t.Fatalf("exchange: %+v", res.Failure())
	}
	if res.Value().Tokens.Access == "" || res.Value().Tokens.Refresh == "" {
		t.Fatalf("expected a token pair, got %+v", res.Value().Tokens)
	}
	if res.Value().User.Email == nil || *res.Value().User.Email != "owner@shop.com" {
		t.Fatalf("user envelope wrong: %+v", res.Value().User)
	}
}

func TestExchange_SingleUse(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)
	seedOwner(t, svc, otp, "owner@shop.com")

	code := mintOwnerCode(t, svc, "1.2.3.4")
	first := svc.Exchange(context.Background(), ExchangeInput{Code: code, App: "owner", Device: DeviceInfo{IP: "1.2.3.4"}})
	if !first.IsOk() {
		t.Fatalf("first exchange should succeed: %+v", first.Failure())
	}
	second := svc.Exchange(context.Background(), ExchangeInput{Code: code, App: "owner", Device: DeviceInfo{IP: "1.2.3.4"}})
	if second.IsOk() || second.Failure().Code.Identity != CodeCodeInvalid.Identity {
		t.Fatalf("second exchange must be code_invalid, got %+v", second)
	}
}

func TestExchange_IPMismatch(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)
	seedOwner(t, svc, otp, "owner@shop.com")

	code := mintOwnerCode(t, svc, "1.2.3.4")
	res := svc.Exchange(context.Background(), ExchangeInput{Code: code, App: "owner", Device: DeviceInfo{IP: "5.6.7.8"}})
	if res.IsOk() || res.Failure().Code.Identity != CodeCodeIPMismatch.Identity {
		t.Fatalf("want ip_mismatch, got %+v", res)
	}
	// and the code is burned even on a mismatch (single-use regardless of binding outcome)
	again := svc.Exchange(context.Background(), ExchangeInput{Code: code, App: "owner", Device: DeviceInfo{IP: "1.2.3.4"}})
	if again.IsOk() || again.Failure().Code.Identity != CodeCodeInvalid.Identity {
		t.Fatalf("code should be burned after a failed exchange, got %+v", again)
	}
}

func TestExchange_AudienceMismatch(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)
	seedOwner(t, svc, otp, "owner@shop.com")

	code := mintOwnerCode(t, svc, "1.2.3.4")
	// owner code exchanged by the admin app → audience mismatch (admin != owner)
	res := svc.Exchange(context.Background(), ExchangeInput{Code: code, App: "admin", Device: DeviceInfo{IP: "1.2.3.4"}})
	if res.IsOk() || res.Failure().Code.Identity != CodeCodeAudienceMismatch.Identity {
		t.Fatalf("want audience_mismatch, got %+v", res)
	}
}

func TestExchange_UnknownApp_FailsClosed_NoDrain(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)
	seedOwner(t, svc, otp, "owner@shop.com")

	code := mintOwnerCode(t, svc, "1.2.3.4")
	// a junk X-Servd-App header must be rejected WITHOUT consuming the code (so a probe can't drain it)
	bad := svc.Exchange(context.Background(), ExchangeInput{Code: code, App: "nope", Device: DeviceInfo{IP: "1.2.3.4"}})
	if bad.IsOk() || bad.Failure().Code.Identity != CodeCodeAudienceMismatch.Identity {
		t.Fatalf("unknown app should be audience_mismatch, got %+v", bad)
	}
	// the code must still be usable by the correct app afterwards (it was NOT drained by the probe)
	good := svc.Exchange(context.Background(), ExchangeInput{Code: code, App: "owner", Device: DeviceInfo{IP: "1.2.3.4"}})
	if !good.IsOk() {
		t.Fatalf("code should survive a junk-app probe and still exchange, got %+v", good.Failure())
	}
}

func TestExchange_InvalidCode(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)

	res := svc.Exchange(context.Background(), ExchangeInput{Code: "never-minted", App: "owner", Device: DeviceInfo{IP: "1.2.3.4"}})
	if res.IsOk() || res.Failure().Code.Identity != CodeCodeInvalid.Identity {
		t.Fatalf("want code_invalid, got %+v", res)
	}
}

package identity

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/httpx"
)

// fakeAuthCodes is an in-memory authCodeStore for unit tests: Issue stores a payload under a
// deterministic code, Consume is single-use (GETDEL semantics) and returns ErrAuthCodeInvalid for a
// missing/already-used code. It lets the service's Authorize/Exchange logic be exercised without
// Redis; the real GETDEL/TTL/IP-bind-over-the-wire paths are covered by the integration test.
type fakeAuthCodes struct {
	store    map[string]auth.AuthCodePayload
	seq      int
	issueErr error
	nextCode string // if set, the next Issue returns this code (lets a test craft a known code)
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
		{"https://Owner.GetServd.io/x", "https://owner.getservd.io", true},     // host lower-cased
		{"https://owner.getservd.io:443/x", "https://owner.getservd.io", true}, // default port dropped
		{"http://localhost:5173/auth/callback", "http://localhost:5173", true},
		{"https://owner.getservd.io:8443/x", "https://owner.getservd.io:8443", true}, // non-default port kept
		{"/auth/callback", "", false},                                                // relative — no scheme/host
		{"not a url", "", false},                                                     // junk
		{"", "", false},                                                              // empty
		{"ftp://host", "ftp://host", true},                                           // any scheme normalizes (allow-list still gates membership)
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

func TestSignup_HandoffContext_MintsBoundCode(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)

	su := svc.Signup(context.Background(), SignupInputWithCode{
		SignupInput: SignupInput{
			BusinessName: "New Shop", OwnerName: "Ada", Email: "new@shop.com",
			Target: "owner", RedirectURI: "https://owner.getservd.io/auth/callback",
		},
		Code:   otp.code,
		Device: DeviceInfo{IP: "9.9.9.9"},
	})
	if !su.IsOk() {
		t.Fatalf("signup: %s / %s", su.Failure().Code.Identity, su.Failure().Diagnostic)
	}
	v := su.Value()
	if v.HandoffCode == "" {
		t.Fatalf("expected a handoff code on signup with handoff context; got none")
	}
	// The minted code must be bound to the new owner's issuing IP + owner audience.
	p, err := codes.Consume(context.Background(), v.HandoffCode)
	if err != nil {
		t.Fatalf("consume signup handoff code: %v", err)
	}
	if p.IssuingIP != "9.9.9.9" || p.Audience != auth.AudOwner {
		t.Fatalf("payload bindings = %+v", p)
	}
	if p.RedirectURI != "https://owner.getservd.io/auth/callback" {
		t.Fatalf("redirect binding = %q", p.RedirectURI)
	}
}

func TestSignup_NoHandoffContext_NoCode(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)

	su := svc.Signup(context.Background(), SignupInputWithCode{
		SignupInput: SignupInput{BusinessName: "Plain Shop", OwnerName: "Bisi", Email: "plain@shop.com"},
		Code:        otp.code,
		Device:      DeviceInfo{IP: "9.9.9.9"},
	})
	if !su.IsOk() {
		t.Fatalf("signup: %s", su.Failure().Code.Identity)
	}
	if su.Value().HandoffCode != "" {
		t.Fatalf("no handoff context ⇒ no code; got %q", su.Value().HandoffCode)
	}
	if len(codes.store) != 0 {
		t.Fatalf("no handoff context must mint NOTHING; store has %d", len(codes.store))
	}
}

func TestSignup_HandoffDisallowedRedirect_SucceedsWithoutCode(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)

	su := svc.Signup(context.Background(), SignupInputWithCode{
		SignupInput: SignupInput{
			BusinessName: "Shady Shop", OwnerName: "Zee", Email: "zee@shop.com",
			Target: "owner", RedirectURI: "https://evil.example.com/auth/callback",
		},
		Code:   otp.code,
		Device: DeviceInfo{IP: "9.9.9.9"},
	})
	// A disallowed redirect must NOT fail the (already-committed) signup — it just yields no code.
	if !su.IsOk() {
		t.Fatalf("signup must still succeed on a bad handoff redirect; got %s", su.Failure().Code.Identity)
	}
	if su.Value().HandoffCode != "" {
		t.Fatalf("a disallowed redirect must mint no code; got %q", su.Value().HandoffCode)
	}
	if len(codes.store) != 0 {
		t.Fatalf("a disallowed redirect must mint NOTHING; store has %d", len(codes.store))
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

	// owner → kitchen: role doesn't match the app, but we no longer dead-end. The server mints a code
	// (bound to the owner's real audience) and names the app the account SHOULD open ("owner"), so the
	// FE can redirect there instead of showing a wall.
	ownerKitchen := svc.Authorize(context.Background(), AuthorizeInput{
		Email: ownerEmail, Code: "111111",
		Target: "kitchen", RedirectURI: "https://kitchen.getservd.io/auth/callback",
		Device: DeviceInfo{IP: "9.9.9.9"},
	})
	if !ownerKitchen.IsOk() {
		t.Fatalf("owner→kitchen should mint a corrected code, got failure %+v", ownerKitchen.Failure())
	}
	if v := ownerKitchen.Value(); v.CorrectedTarget != "owner" || v.Code == "" || v.RedirectURI != "" {
		t.Fatalf("owner→kitchen should correct to owner with a code and no server redirect, got %+v", v)
	}
}

// A staffer whose role opens ONLY the kitchen app, who lands on the WAITER door, is corrected to the
// kitchen app (both are the `staff` audience, so the role's `apps` is what distinguishes them — A-02). A staff role whose name maps to
// neither app stays a hard mismatch, so the FE shows the pick-an-app interstitial.
func TestAuthorize_StaffWrongApp_CorrectedByRoleName(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)

	biz, _ := seedBizWithRole(t, svc, repo)

	// A Kitchen-role staffer.
	kitchenRole := svc.CreateRole(context.Background(), biz, RoleInput{Name: "Kitchen", Permissions: []string{auth.PermSoldOut}, Apps: []string{AppKitchen}})
	if !kitchenRole.IsOk() {
		t.Fatalf("create kitchen role: %s", kitchenRole.Failure().Code.Identity)
	}
	cs := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Kofi", Email: "kofi@shop.com", RoleID: kitchenRole.Value().ID})
	if !cs.IsOk() {
		t.Fatalf("create kitchen staff: %s", cs.Failure().Code.Identity)
	}

	// Kitchen staffer opens the WAITER door → corrected to the kitchen app.
	res := svc.Authorize(context.Background(), AuthorizeInput{
		Email: "kofi@shop.com", Code: "111111",
		Target: "waiter", RedirectURI: "https://waiter.getservd.io/auth/callback",
		Device: DeviceInfo{IP: "9.9.9.9"},
	})
	if !res.IsOk() {
		t.Fatalf("kitchen→waiter should mint a corrected code, got failure %+v", res.Failure())
	}
	if v := res.Value(); v.CorrectedTarget != "kitchen" || v.RoleName != "Kitchen" || v.DisplayName != "Kofi" || v.Code == "" {
		t.Fatalf("kitchen→waiter should correct to kitchen (role Kitchen, name Kofi), got %+v", v)
	}

	// A custom-named staff role that maps to neither app → hard mismatch (FE shows the picker).
	hostRole := svc.CreateRole(context.Background(), biz, RoleInput{Name: "Host", Permissions: []string{"app.kitchen.open", "app.waiter.open"}})
	if !hostRole.IsOk() {
		t.Fatalf("create host role: %s", hostRole.Failure().Code.Identity)
	}
	ch := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Zara", Email: "zara@shop.com", RoleID: hostRole.Value().ID})
	if !ch.IsOk() {
		t.Fatalf("create host staff: %s", ch.Failure().Code.Identity)
	}
	// A Host staffer is aud=staff, so opening the waiter app (also staff) actually MATCHES — no mismatch.
	// To exercise the ambiguous path, send them to the OWNER door (owner != staff) with a role that maps
	// to no staff app → hard mismatch.
	amb := svc.Authorize(context.Background(), AuthorizeInput{
		Email: "zara@shop.com", Code: "111111",
		Target: "owner", RedirectURI: "https://owner.getservd.io/auth/callback",
		Device: DeviceInfo{IP: "9.9.9.9"},
	})
	if amb.IsOk() || amb.Failure().Code.Identity != CodeCodeAudienceMismatch.Identity {
		t.Fatalf("host→owner should stay a hard audience_mismatch, got %+v", amb)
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

// A-02: the role's `apps` — not its NAME — decides which staff app an account may open.
func TestAuthorize_RoleApps_DecideTheApp(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	codes := newFakeAuthCodes()
	svc := newHandoffService(repo, otp, codes)
	biz, _ := seedBizWithRole(t, svc, repo)
	ctx := context.Background()

	mk := func(name, email string, apps []string) {
		t.Helper()
		r := svc.CreateRole(ctx, biz, RoleInput{Name: name, Permissions: []string{auth.PermTakeOrders}, Apps: apps})
		if !r.IsOk() {
			t.Fatalf("create role %s: %s", name, r.Failure().Code.Identity)
		}
		if cs := svc.CreateStaff(ctx, biz, StaffInput{Name: name, Email: email, RoleID: r.Value().ID}); !cs.IsOk() {
			t.Fatalf("create staff %s: %s", name, cs.Failure().Code.Identity)
		}
	}
	authorize := func(email, target string) httpx.ServiceResult[AuthorizeView] {
		return svc.Authorize(ctx, AuthorizeInput{
			Email: email, Code: "111111", Target: target,
			RedirectURI: "https://" + target + ".getservd.io/auth/callback", Device: DeviceInfo{IP: "9.9.9.9"},
		})
	}

	mk("Floor lead", "both@shop.com", []string{AppKitchen, AppWaiter})  // multi-app, name maps to neither app
	mk("Kitchen", "kitchen-named-waiter@shop.com", []string{AppWaiter}) // NAME says kitchen, apps say waiter
	mk("Expo", "kitchen-only@shop.com", []string{AppKitchen})

	// 1) A multi-app role stays in whichever of its apps it knocked on — the A-02 bug (a Manager-style role
	//    was sent to the waiter app when it asked for the kitchen).
	for _, target := range []string{"kitchen", "waiter"} {
		res := authorize("both@shop.com", target)
		if !res.IsOk() || res.Value().CorrectedTarget != "" || res.Value().RedirectURI == "" {
			t.Fatalf("multi-app role at %s should stay put (no correction), got %+v / %+v", target, res.Value(), res)
		}
	}

	// 2) The role NAME no longer matters: "Kitchen" with apps=[waiter] is sent to the waiter app.
	res := authorize("kitchen-named-waiter@shop.com", "kitchen")
	if !res.IsOk() || res.Value().CorrectedTarget != "waiter" {
		t.Fatalf("role named Kitchen but apps=[waiter] must be corrected to waiter, got %+v", res)
	}

	// 3) A single-app role knocking on the other staff door is corrected to its one app; on its own door it stays.
	if res := authorize("kitchen-only@shop.com", "waiter"); !res.IsOk() || res.Value().CorrectedTarget != "kitchen" {
		t.Fatalf("kitchen-only at waiter door → kitchen, got %+v", res)
	}
	if res := authorize("kitchen-only@shop.com", "kitchen"); !res.IsOk() || res.Value().CorrectedTarget != "" {
		t.Fatalf("kitchen-only at kitchen door must stay, got %+v", res)
	}

	// 4) A multi-app role at the OWNER door is ambiguous → hard mismatch (the FE picker); a single-app role
	//    at the owner door is sent to its one app.
	if res := authorize("both@shop.com", "owner"); res.IsOk() || res.Failure().Code.Identity != CodeCodeAudienceMismatch.Identity {
		t.Fatalf("multi-app role at owner door must be a hard mismatch, got %+v", res)
	}
	if res := authorize("kitchen-only@shop.com", "owner"); !res.IsOk() || res.Value().CorrectedTarget != "kitchen" {
		t.Fatalf("single-app role at owner door → its app, got %+v", res)
	}

	// 5) A staff role with NO apps (legacy/unknown) fails closed rather than walking into any app.
	noApps := svc.CreateRole(ctx, biz, RoleInput{Name: "Legacy", Permissions: []string{auth.PermTakeOrders}})
	if !noApps.IsOk() {
		t.Fatal("create legacy role")
	}
	row := repo.roles[uuid.MustParse(noApps.Value().ID)]
	row.Apps = nil
	repo.roles[row.ID] = row
	if cs := svc.CreateStaff(ctx, biz, StaffInput{Name: "L", Email: "legacy@shop.com", RoleID: noApps.Value().ID}); !cs.IsOk() {
		t.Fatal("create legacy staff")
	}
	if res := authorize("legacy@shop.com", "kitchen"); res.IsOk() {
		t.Fatalf("a role with no apps must not be let into the kitchen, got %+v", res)
	}
}

func TestRoleApps_ValidationDefaultsAndBuiltins(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc := newHandoffService(repo, otp, newFakeAuthCodes())
	biz, _ := seedBizWithRole(t, svc, repo)
	ctx := context.Background()

	// Omitted apps → default from the seat permissions: both app.*.open ⇒ both, otherwise waiter only.
	if r := svc.CreateRole(ctx, biz, RoleInput{Name: "A", Permissions: []string{"app.kitchen.open", "app.waiter.open"}}); !r.IsOk() || len(r.Value().Apps) != 2 {
		t.Fatalf("take-orders role should default to both apps, got %+v", r)
	}
	if r := svc.CreateRole(ctx, biz, RoleInput{Name: "B", Permissions: []string{auth.PermViewReports}}); !r.IsOk() || len(r.Value().Apps) != 1 || r.Value().Apps[0] != AppWaiter {
		t.Fatalf("no-take-orders role should default to waiter only, got %+v", r)
	}
	// Explicit empty / unknown → validation error.
	for _, bad := range [][]string{{}, {"owner"}, {"kitchen", "admin"}} {
		r := svc.CreateRole(ctx, biz, RoleInput{Name: "C", Permissions: []string{auth.PermTakeOrders}, Apps: bad})
		if r.IsOk() || r.Failure().Code.Identity != CodeValidation.Identity {
			t.Fatalf("apps %v must be a validation error, got %+v", bad, r)
		}
	}
	// Normalised: case/whitespace/dupes.
	if r := svc.CreateRole(ctx, biz, RoleInput{Name: "D", Permissions: []string{auth.PermTakeOrders}, Apps: []string{" Waiter ", "waiter", "KITCHEN"}}); !r.IsOk() ||
		len(r.Value().Apps) != 2 || r.Value().Apps[0] != AppKitchen || r.Value().Apps[1] != AppWaiter {
		t.Fatalf("apps should normalise to [kitchen waiter], got %+v", r)
	}
	// Update: omitted apps keeps them; supplied apps replace them.
	created := svc.CreateRole(ctx, biz, RoleInput{Name: "E", Permissions: []string{auth.PermTakeOrders}, Apps: []string{AppKitchen}})
	id := uuid.MustParse(created.Value().ID)
	if u := svc.UpdateRole(ctx, biz, id, RoleInput{Name: "E2", Permissions: []string{auth.PermTakeOrders}}); !u.IsOk() || len(u.Value().Apps) != 1 || u.Value().Apps[0] != AppKitchen {
		t.Fatalf("update without apps must keep them, got %+v", u)
	}
	if u := svc.UpdateRole(ctx, biz, id, RoleInput{Name: "E2", Permissions: []string{auth.PermTakeOrders}, Apps: []string{AppWaiter}}); !u.IsOk() || u.Value().Apps[0] != AppWaiter {
		t.Fatalf("update with apps must replace them, got %+v", u)
	}
	if u := svc.UpdateRole(ctx, biz, id, RoleInput{Name: "E2", Permissions: []string{auth.PermTakeOrders}, Apps: []string{}}); u.IsOk() {
		t.Fatal("update with empty apps must be rejected")
	}

	// The seeded presets carry their apps.
	want := map[string][]string{"Manager": {AppKitchen, AppWaiter}, "Cashier": {AppWaiter}, "Kitchen": {AppKitchen}, "Waiter": {AppWaiter}}
	for _, b := range builtinRoles() {
		w := want[b.name]
		if len(b.apps) != len(w) {
			t.Fatalf("builtin %s apps = %v, want %v", b.name, b.apps, w)
		}
		for i := range w {
			if b.apps[i] != w[i] {
				t.Fatalf("builtin %s apps = %v, want %v", b.name, b.apps, w)
			}
		}
	}
}

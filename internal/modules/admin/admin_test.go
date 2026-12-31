package admin

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// testLog returns a discarding logger for tests (always-compiled so the integration file can use it
// under the `integration` tag too).
func testLog(_ *testing.T) *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// ---- fakes ----

type fakeRepo struct {
	byEmail         map[string]db.AdminUser
	byID            map[uuid.UUID]db.AdminUser
	businesses      map[uuid.UUID]db.AdminBusinessDetailRow
	suspended       map[uuid.UUID]string // id -> reason
	sessionsRevoked map[uuid.UUID]bool   // id -> sessions revoked on suspend (BUG-08)
	counts          db.AdminPlatformCountsRow
}

func newRepo() *fakeRepo {
	return &fakeRepo{
		byEmail:         map[string]db.AdminUser{},
		byID:            map[uuid.UUID]db.AdminUser{},
		businesses:      map[uuid.UUID]db.AdminBusinessDetailRow{},
		suspended:       map[uuid.UUID]string{},
		sessionsRevoked: map[uuid.UUID]bool{},
	}
}

func (f *fakeRepo) add(a db.AdminUser) {
	f.byEmail[a.Email] = a
	f.byID[a.ID] = a
}

func (f *fakeRepo) GetAdminByEmail(_ context.Context, email string) (db.AdminUser, bool, error) {
	a, ok := f.byEmail[email]
	return a, ok, nil
}
func (f *fakeRepo) GetAdmin(_ context.Context, id uuid.UUID) (db.AdminUser, bool, error) {
	a, ok := f.byID[id]
	return a, ok, nil
}
func (f *fakeRepo) UpsertBootstrap(_ context.Context, email, name string) (db.AdminUser, error) {
	a := db.AdminUser{ID: uuid.New(), Email: email, Name: name, Role: auth.AdminRoleSuper, Active: true, CreatedAt: time.Now()}
	f.add(a)
	return a, nil
}
func (f *fakeRepo) CreateAdmin(_ context.Context, p db.CreateAdminUserParams) (db.AdminUser, error) {
	a := db.AdminUser{ID: uuid.New(), Email: p.Email, Name: p.Name, Role: p.Role, Active: p.Active, CreatedAt: time.Now()}
	f.add(a)
	return a, nil
}
func (f *fakeRepo) SetRole(_ context.Context, id uuid.UUID, role string) error {
	a := f.byID[id]
	a.Role = role
	f.add(a)
	return nil
}
func (f *fakeRepo) SetActive(_ context.Context, id uuid.UUID, active bool) error {
	a := f.byID[id]
	a.Active = active
	f.add(a)
	return nil
}
func (f *fakeRepo) TouchSeen(_ context.Context, _ uuid.UUID) error { return nil }
func (f *fakeRepo) ListAdmins(_ context.Context) ([]db.AdminUser, error) {
	out := []db.AdminUser{}
	for _, a := range f.byID {
		out = append(out, a)
	}
	return out, nil
}
func (f *fakeRepo) ListBusinesses(_ context.Context, _ db.AdminListBusinessesParams) ([]db.AdminListBusinessesRow, error) {
	return nil, nil
}
func (f *fakeRepo) CountBusinesses(_ context.Context, _, _ *string) (int64, error) {
	return int64(len(f.businesses)), nil
}
func (f *fakeRepo) BusinessDetail(_ context.Context, id uuid.UUID) (db.AdminBusinessDetailRow, bool, error) {
	b, ok := f.businesses[id]
	return b, ok, nil
}
func (f *fakeRepo) Suspend(_ context.Context, id uuid.UUID, reason string, _ uuid.UUID) error {
	b := f.businesses[id]
	b.Status = "suspended"
	r := reason
	b.SuspendedReason = &r
	f.businesses[id] = b
	f.suspended[id] = reason
	return nil
}
func (f *fakeRepo) RevokeBusinessSessions(_ context.Context, id uuid.UUID) error {
	f.sessionsRevoked[id] = true
	return nil
}
func (f *fakeRepo) Reactivate(_ context.Context, id uuid.UUID) error {
	b := f.businesses[id]
	b.Status = "active"
	b.SuspendedReason = nil
	f.businesses[id] = b
	delete(f.suspended, id)
	return nil
}
func (f *fakeRepo) PlatformCounts(_ context.Context) (db.AdminPlatformCountsRow, error) {
	return f.counts, nil
}

type fakeTokens struct{ minted int }

func (t *fakeTokens) MintAdmin(_ uuid.UUID, _ string, _ []string) (string, int64, error) {
	t.minted++
	return "tok-" + uuid.NewString(), time.Now().Add(15 * time.Minute).Unix(), nil
}

// fakeChallenge simulates the OTP store: issue stores a fixed code; verify matches it and models
// the expired / wrong / too-many branches by sentinel codes.
type fakeChallenge struct {
	code    string
	issued  bool
	resend  bool // Issue returns ErrResendTooSoon
	outcome error
}

func (c *fakeChallenge) Issue(_ context.Context, _ string) (string, error) {
	if c.resend {
		return "", auth.ErrResendTooSoon
	}
	c.issued = true
	if c.code == "" {
		c.code = "123456"
	}
	return c.code, nil
}
func (c *fakeChallenge) Verify(_ context.Context, _, code string) error {
	if c.outcome != nil {
		return c.outcome
	}
	if code != c.code {
		return auth.ErrWrongCode
	}
	return nil
}

type fakeSender struct{ sent int }

func (s *fakeSender) SendOTP(_ context.Context, _, _ string) error { s.sent++; return nil }

type fakeProviders struct {
	active   map[string]string
	names    map[string][]string
	switched int
}

func newProviders() *fakeProviders {
	return &fakeProviders{
		active: map[string]string{"payment": "mock", "otp": "mock", "email": "resend", "vision": "mock"},
		names:  map[string][]string{"payment": {"mock", "payshiga"}, "otp": {"mock"}, "email": {"mock", "resend"}, "vision": {"mock"}},
	}
}
func (p *fakeProviders) Capabilities() []string                    { return []string{"payment", "otp", "email", "vision"} }
func (p *fakeProviders) RegisteredNames(c string) []string         { return p.names[c] }
func (p *fakeProviders) Active(_ context.Context, c string) string { return p.active[c] }
func (p *fakeProviders) Switch(_ context.Context, c, name string, _ *uuid.UUID) error {
	for _, n := range p.names[c] {
		if n == name {
			p.active[c] = name
			p.switched++
			return nil
		}
	}
	return errors.New("providers: no " + c + " impl registered for " + name)
}

type fakeFlags struct{ store map[string]string }

func (f *fakeFlags) GetGlobalString(_ context.Context, key, def string) string {
	if v, ok := f.store[key]; ok {
		return v
	}
	return def
}
func (f *fakeFlags) SetGlobal(_ context.Context, key string, value any, _ *uuid.UUID) error {
	if f.store == nil {
		f.store = map[string]string{}
	}
	f.store[key], _ = value.(string)
	return nil
}

type fakeMoney struct {
	refunds, retries int
	refundErr        error // if set, Refund returns it (and does not count)
	retryErr         error // if set, RetryPayout returns it (and does not count)
}

func (m *fakeMoney) Refund(_ context.Context, _, _ uuid.UUID, _ money.Money, _ string) error {
	if m.refundErr != nil {
		return m.refundErr
	}
	m.refunds++
	return nil
}
func (m *fakeMoney) RetryPayout(_ context.Context, _, _ uuid.UUID) error {
	if m.retryErr != nil {
		return m.retryErr
	}
	m.retries++
	return nil
}

type fakeAudit struct{ events []audit.Event }

func (a *fakeAudit) Write(_ context.Context, e audit.Event) error {
	a.events = append(a.events, e)
	return nil
}
func (a *fakeAudit) List(_ context.Context, _ audit.Query) ([]audit.Event, error) {
	return a.events, nil
}

// ---- harness ----

type kit struct {
	svc   *service
	repo  *fakeRepo
	tok   *fakeTokens
	otp   *fakeChallenge
	snd   *fakeSender
	prov  *fakeProviders
	flags *fakeFlags
	money *fakeMoney
	audit *fakeAudit
}

func newKit() *kit {
	repo := newRepo()
	tok := &fakeTokens{}
	otp := &fakeChallenge{}
	snd := &fakeSender{}
	prov := newProviders()
	flags := &fakeFlags{store: map[string]string{}}
	mon := &fakeMoney{}
	aud := &fakeAudit{}
	return &kit{
		svc:  NewService(repo, tok, otp, snd, prov, flags, mon, aud, nil),
		repo: repo, tok: tok, otp: otp, snd: snd, prov: prov, flags: flags, money: mon, audit: aud,
	}
}

func seedAdmin(k *kit, role string) db.AdminUser {
	a := db.AdminUser{ID: uuid.New(), Email: "ops@servd.test", Name: "Ops", Role: role, Active: true, CreatedAt: time.Now()}
	k.repo.add(a)
	return a
}

func superPrincipal(a db.AdminUser) Principal {
	return Principal{AdminID: a.ID, Role: a.Role, Perms: auth.AdminRolePerms(a.Role)}
}

// ---- auth ----

func TestRequestOTP_UnknownEmail_SilentOK_NoSend(t *testing.T) {
	k := newKit()
	r := k.svc.RequestOTP(context.Background(), LoginStartReq{Email: "nobody@servd.test"})
	if !r.IsOk() || r.SuccessCode().Identity != CodeOTPSent.Identity {
		t.Fatalf("want silent OTP-sent OK, got ok=%v code=%v", r.IsOk(), code(r))
	}
	if k.snd.sent != 0 || k.otp.issued {
		t.Fatalf("must NOT issue or send to a non-operator (sent=%d issued=%v)", k.snd.sent, k.otp.issued)
	}
}

func TestRequestOTP_KnownEmail_IssuesAndSends(t *testing.T) {
	k := newKit()
	seedAdmin(k, auth.AdminRoleSupport)
	r := k.svc.RequestOTP(context.Background(), LoginStartReq{Email: "ops@servd.test"})
	if !r.IsOk() {
		t.Fatalf("want OK, got %v", code(r))
	}
	if !k.otp.issued || k.snd.sent != 1 {
		t.Fatalf("want issue+send, got issued=%v sent=%d", k.otp.issued, k.snd.sent)
	}
}

func TestRequestOTP_ResendTooSoon(t *testing.T) {
	k := newKit()
	seedAdmin(k, auth.AdminRoleSupport)
	k.otp.resend = true
	r := k.svc.RequestOTP(context.Background(), LoginStartReq{Email: "ops@servd.test"})
	if r.IsOk() || code(r) != CodeOTPResendSoon.Identity {
		t.Fatalf("want resend-too-soon, got ok=%v code=%v", r.IsOk(), code(r))
	}
}

func TestVerifyOTP_Success_MintsAndAudits(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleFinanceOps)
	k.otp.code = "654321"
	r := k.svc.VerifyOTP(context.Background(), LoginVerifyReq{Email: a.Email, Code: "654321"})
	if !r.IsOk() || code(r) != CodeLoggedIn.Identity {
		t.Fatalf("want logged-in, got ok=%v code=%v", r.IsOk(), code(r))
	}
	if k.tok.minted != 1 {
		t.Fatalf("want a token minted, got %d", k.tok.minted)
	}
	sess := r.Value()
	if len(sess.Admin.Perms) == 0 || !auth.HasPerm(sess.Admin.Perms, auth.AdminPermMoney) {
		t.Fatalf("finance_ops should carry admin:money, got %v", sess.Admin.Perms)
	}
	if !hasAction(k.audit.events, audit.ActionSignedIn) {
		t.Fatalf("expected a signed_in audit event")
	}
}

func TestVerifyOTP_WrongExpiredTooMany_DistinctCodes(t *testing.T) {
	cases := []struct {
		name    string
		outcome error
		want    string
	}{
		{"wrong", auth.ErrWrongCode, CodeOTPWrong.Identity},
		{"expired", auth.ErrNoChallenge, CodeOTPExpired.Identity},
		{"toomany", auth.ErrTooManyTries, CodeOTPTooMany.Identity},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			k := newKit()
			a := seedAdmin(k, auth.AdminRoleSupport)
			k.otp.outcome = c.outcome
			r := k.svc.VerifyOTP(context.Background(), LoginVerifyReq{Email: a.Email, Code: "000000"})
			if r.IsOk() || code(r) != c.want {
				t.Fatalf("want %s, got ok=%v code=%v", c.want, r.IsOk(), code(r))
			}
			if k.tok.minted != 0 {
				t.Fatalf("must not mint on failed verify")
			}
		})
	}
}

func TestVerifyOTP_NotAnAdmin(t *testing.T) {
	k := newKit()
	r := k.svc.VerifyOTP(context.Background(), LoginVerifyReq{Email: "ghost@servd.test", Code: "123456"})
	if r.IsOk() || code(r) != CodeNotAnAdmin.Identity {
		t.Fatalf("want not-an-admin, got ok=%v code=%v", r.IsOk(), code(r))
	}
}

// ---- providers ----

func TestSwitchProvider_OK_Audits(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleSuper)
	r := k.svc.SwitchProvider(context.Background(), superPrincipal(a), SwitchProviderReq{Capability: "payment", Name: "payshiga"})
	if !r.IsOk() || code(r) != CodeProviderSet.Identity {
		t.Fatalf("want provider-set, got ok=%v code=%v", r.IsOk(), code(r))
	}
	if k.prov.active["payment"] != "payshiga" {
		t.Fatalf("active payment should be payshiga, got %s", k.prov.active["payment"])
	}
	if !hasAction(k.audit.events, audit.ActionProviderSwitched) {
		t.Fatalf("expected provider_switched audit event")
	}
}

func TestSwitchProvider_UnknownName_422(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleSuper)
	r := k.svc.SwitchProvider(context.Background(), superPrincipal(a), SwitchProviderReq{Capability: "payment", Name: "stripe"})
	if r.IsOk() || code(r) != CodeBadProvider.Identity {
		t.Fatalf("want bad-provider, got ok=%v code=%v", r.IsOk(), code(r))
	}
}

// ---- flags ----

func TestSetConfig_NotAllowListed_Validation(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleSuper)
	r := k.svc.SetConfig(context.Background(), superPrincipal(a), SetFlagReq{Key: "secret.master_key", Value: "x"})
	if r.IsOk() || code(r) != CodeValidation.Identity {
		t.Fatalf("want validation, got ok=%v code=%v", r.IsOk(), code(r))
	}
	if _, set := k.flags.store["secret.master_key"]; set {
		t.Fatalf("must not write a non-allow-listed key")
	}
}

func TestSetConfig_AllowListed_OK(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleSuper)
	r := k.svc.SetConfig(context.Background(), superPrincipal(a), SetFlagReq{Key: "platform.signups_open", Value: "false"})
	if !r.IsOk() || code(r) != CodeConfigSet.Identity {
		t.Fatalf("want config-set, got ok=%v code=%v", r.IsOk(), code(r))
	}
	if k.flags.store["platform.signups_open"] != "false" {
		t.Fatalf("flag not written")
	}
	if !hasAction(k.audit.events, audit.ActionFlagChanged) {
		t.Fatalf("expected flag_changed audit event")
	}
}

// ---- businesses ----

func seedBusiness(k *kit, status string) uuid.UUID {
	id := uuid.New()
	k.repo.businesses[id] = db.AdminBusinessDetailRow{ID: id, Name: "Bukka", Slug: "bukka", Status: status, Currency: "NGN"}
	return id
}

func TestSuspend_OK_ThenNotSuspendable(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleSupport)
	id := seedBusiness(k, "active")
	r := k.svc.SuspendBusiness(context.Background(), superPrincipal(a), id, SuspendReq{Reason: "fraud review"})
	if !r.IsOk() || code(r) != CodeBusinessSuspended.Identity {
		t.Fatalf("want suspended, got ok=%v code=%v", r.IsOk(), code(r))
	}
	if r.Value().Status != "suspended" {
		t.Fatalf("status should be suspended, got %s", r.Value().Status)
	}
	if !hasAction(k.audit.events, audit.ActionBusinessSuspended) {
		t.Fatalf("expected business_suspended audit event")
	}
	// second suspend is a conflict
	r2 := k.svc.SuspendBusiness(context.Background(), superPrincipal(a), id, SuspendReq{Reason: "again"})
	if r2.IsOk() || code(r2) != CodeNotSuspendable.Identity {
		t.Fatalf("want not-suspendable, got ok=%v code=%v", r2.IsOk(), code(r2))
	}
}

func TestReactivate_RequiresSuspended(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleSupport)
	id := seedBusiness(k, "active")
	r := k.svc.ReactivateBusiness(context.Background(), superPrincipal(a), id)
	if r.IsOk() || code(r) != CodeNotReactivatable.Identity {
		t.Fatalf("want not-reactivatable on an active business, got ok=%v code=%v", r.IsOk(), code(r))
	}
}

func TestSuspend_UnknownBusiness_NotFound(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleSupport)
	r := k.svc.SuspendBusiness(context.Background(), superPrincipal(a), uuid.New(), SuspendReq{Reason: "x"})
	if r.IsOk() || code(r) != CodeBusinessNotFound.Identity {
		t.Fatalf("want business-not-found, got ok=%v code=%v", r.IsOk(), code(r))
	}
}

// ---- money ops ----

func TestIssueRefund_DelegatesAndAudits(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleFinanceOps)
	r := k.svc.IssueRefund(context.Background(), superPrincipal(a), AdminRefundReq{
		BusinessID: uuid.NewString(), PaymentID: uuid.NewString(), AmountMinor: 0, Reason: "goodwill",
	})
	if !r.IsOk() || code(r) != CodeRefundIssued.Identity {
		t.Fatalf("want refund-issued, got ok=%v code=%v", r.IsOk(), code(r))
	}
	if k.money.refunds != 1 {
		t.Fatalf("refund not delegated")
	}
	if !hasAction(k.audit.events, audit.ActionRefundIssued) {
		t.Fatalf("expected refund_issued audit event")
	}
}

func TestRetryPayout_DelegatesAndAudits(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleFinanceOps)
	r := k.svc.RetryPayout(context.Background(), superPrincipal(a), AdminPayoutRetryReq{
		BusinessID: uuid.NewString(), PayoutID: uuid.NewString(),
	})
	if !r.IsOk() || code(r) != CodePayoutRetried.Identity {
		t.Fatalf("want payout-retried, got ok=%v code=%v", r.IsOk(), code(r))
	}
	if k.money.retries != 1 {
		t.Fatalf("retry not delegated")
	}
}

// MO-F1: a business-rule rejection from the money seam (carried via codes.NewError) must be relayed
// with its OWN code + 4xx status, not flattened to CodePersist/500. A refund-too-much (SV-PAY-ERR-0022,
// 409 conflict) is the canonical case.
func TestIssueRefund_BusinessRuleRejection_Relays4xxNot500(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleFinanceOps)
	refundTooMuch := codes.New("SV-TEST-ERR-9022", "test.refund_too_much", codes.SevConflict, http.StatusConflict)
	k.money.refundErr = codes.NewError(refundTooMuch, "refund exceeds remaining")
	r := k.svc.IssueRefund(context.Background(), superPrincipal(a), AdminRefundReq{
		BusinessID: uuid.NewString(), PaymentID: uuid.NewString(), AmountMinor: 999999, Reason: "oops",
	})
	if r.IsOk() {
		t.Fatalf("expected failure")
	}
	if got := r.Failure().Code.Identity; got != refundTooMuch.Identity {
		t.Fatalf("want relayed business-rule code %s, got %s (MO-F1: must not be CodePersist)", refundTooMuch.Identity, got)
	}
	if got := r.Failure().Code.HTTPStatus; got != http.StatusConflict {
		t.Fatalf("want 409 from the relayed code, got %d", got)
	}
	if hasAction(k.audit.events, audit.ActionRefundIssued) {
		t.Fatalf("a rejected refund must not write a refund_issued audit event")
	}
}

// MO-F1: a raw, uncoded error from the money seam (a genuine infra fault) still maps to CodePersist/500.
func TestIssueRefund_RawError_FallsBackTo500(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleFinanceOps)
	k.money.refundErr = errors.New("db connection reset")
	r := k.svc.IssueRefund(context.Background(), superPrincipal(a), AdminRefundReq{
		BusinessID: uuid.NewString(), PaymentID: uuid.NewString(), AmountMinor: 0, Reason: "x",
	})
	if r.IsOk() || code(r) != CodePersist.Identity {
		t.Fatalf("want CodePersist fallback for a raw infra error, got ok=%v code=%v", r.IsOk(), code(r))
	}
	if r.Failure().Code.HTTPStatus != http.StatusInternalServerError {
		t.Fatalf("raw infra error must stay a 500, got %d", r.Failure().Code.HTTPStatus)
	}
}

// MO-F1: a server-fault code carried from the money seam is NOT relayed as-is to the client — it still
// maps to CodePersist (a deeper 500 shouldn't leak another module's internal fault identity).
func TestRetryPayout_ServerFaultCode_FallsBackTo500(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleFinanceOps)
	deepFault := codes.New("SV-TEST-ERR-9500", "test.deep_fault", codes.SevServerFault, http.StatusInternalServerError)
	k.money.retryErr = codes.NewError(deepFault, "ledger write failed")
	r := k.svc.RetryPayout(context.Background(), superPrincipal(a), AdminPayoutRetryReq{
		BusinessID: uuid.NewString(), PayoutID: uuid.NewString(),
	})
	if r.IsOk() || code(r) != CodePersist.Identity {
		t.Fatalf("want CodePersist for a relayed server-fault, got ok=%v code=%v", r.IsOk(), code(r))
	}
}

// ---- trace-a-code ----

func TestTraceCode_FoundAndNotFound(t *testing.T) {
	k := newKit()
	r := k.svc.TraceCode(context.Background(), CodeLoggedIn.Identity)
	if !r.IsOk() || r.Value().Identity != CodeLoggedIn.Identity {
		t.Fatalf("want the logged-in code back, got ok=%v id=%v", r.IsOk(), r.Value().Identity)
	}
	if r.Value().HTTPStatus != CodeLoggedIn.HTTPStatus {
		t.Fatalf("status should be carried, got %d", r.Value().HTTPStatus)
	}
	nf := k.svc.TraceCode(context.Background(), "SV-NOPE-ERR-9999")
	if nf.IsOk() || code(nf) != CodeCodeNotFound.Identity {
		t.Fatalf("want code-not-found, got ok=%v code=%v", nf.IsOk(), code(nf))
	}
}

func TestListCodes_IncludesAdminCodes(t *testing.T) {
	k := newKit()
	r := k.svc.ListCodes(context.Background())
	if !r.IsOk() {
		t.Fatalf("want OK")
	}
	found := false
	for _, c := range r.Value() {
		if c.Identity == CodeLoggedIn.Identity {
			found = true
		}
	}
	if !found {
		t.Fatalf("the code registry snapshot should include admin codes")
	}
}

// ---- operators ----

func TestCreateAdmin_BadRole(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleSuper)
	r := k.svc.CreateAdmin(context.Background(), superPrincipal(a), CreateAdminReq{Email: "new@servd.test", Role: "wizard"})
	if r.IsOk() || code(r) != CodeBadRole.Identity {
		t.Fatalf("want bad-role, got ok=%v code=%v", r.IsOk(), code(r))
	}
}

func TestCreateAdmin_OK(t *testing.T) {
	k := newKit()
	a := seedAdmin(k, auth.AdminRoleSuper)
	r := k.svc.CreateAdmin(context.Background(), superPrincipal(a), CreateAdminReq{Email: "new@servd.test", Name: "New", Role: auth.AdminRoleReadOnly})
	if !r.IsOk() || code(r) != CodeAdminCreated.Identity {
		t.Fatalf("want admin-created, got ok=%v code=%v", r.IsOk(), code(r))
	}
	if r.Value().Role != auth.AdminRoleReadOnly {
		t.Fatalf("role mismatch")
	}
}

// ---- bootstrap ----

func TestEnsureBootstrap_EmptyIsNoOp(t *testing.T) {
	k := newKit()
	if err := k.svc.EnsureBootstrap(context.Background(), "", "x"); err != nil {
		t.Fatalf("empty email must be a no-op, got %v", err)
	}
	if len(k.repo.byEmail) != 0 {
		t.Fatalf("no operator should be created for an empty bootstrap email")
	}
}

func TestEnsureBootstrap_Upserts(t *testing.T) {
	k := newKit()
	if err := k.svc.EnsureBootstrap(context.Background(), "Boss@Servd.Test", "Boss"); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if _, ok := k.repo.byEmail["boss@servd.test"]; !ok {
		t.Fatalf("bootstrap should upsert a lower-cased super_admin")
	}
}

// ---- role perm mapping (contract) ----

func TestAdminRolePerms_Contract(t *testing.T) {
	if len(auth.AdminRolePerms(auth.AdminRoleSuper)) != len(auth.AdminAllPerms) {
		t.Fatalf("super_admin must hold every admin perm")
	}
	if auth.HasPerm(auth.AdminRolePerms(auth.AdminRoleReadOnly), auth.AdminPermMoney) {
		t.Fatalf("read_only must NOT hold admin:money")
	}
	if !auth.HasPerm(auth.AdminRolePerms(auth.AdminRoleFinanceOps), auth.AdminPermMoney) {
		t.Fatalf("finance_ops must hold admin:money")
	}
	if auth.HasPerm(auth.AdminRolePerms(auth.AdminRoleSupport), auth.AdminPermMoney) {
		t.Fatalf("support must NOT hold admin:money")
	}
}

// ---- helpers ----

// code returns the identity of whichever code a result carries — the failure's code when it failed,
// the success code when it succeeded. Lets a test assert the exact branch regardless of outcome.
func code[T any](r httpx.ServiceResult[T]) string {
	if r.IsOk() {
		return r.SuccessCode().Identity
	}
	return r.Failure().Code.Identity
}

func hasAction(events []audit.Event, action string) bool {
	for _, e := range events {
		if e.Action == action {
			return true
		}
	}
	return false
}

// ---- operator grants: no escalation (sprint 022 stage 0, F-031) ----

func addOp(k *kit, email, role string, active bool) db.AdminUser {
	a := db.AdminUser{ID: uuid.New(), Email: email, Name: email, Role: role, Active: active, CreatedAt: time.Now()}
	k.repo.add(a)
	return a
}

func TestCreateAdmin_SupportCannotMintSuperAdmin(t *testing.T) {
	k := newKit()
	sup := addOp(k, "support@servd.test", auth.AdminRoleSupport, true)
	r := k.svc.CreateAdmin(context.Background(), superPrincipal(sup), CreateAdminReq{Email: "evil@servd.test", Role: auth.AdminRoleSuper})
	if r.IsOk() || code(r) != CodeCannotGrant.Identity {
		t.Fatalf("support minting super_admin: want cannot-grant, got ok=%v code=%v", r.IsOk(), code(r))
	}
	// finance_ops holds money/config perms support lacks → also refused
	r = k.svc.CreateAdmin(context.Background(), superPrincipal(sup), CreateAdminReq{Email: "fin@servd.test", Role: auth.AdminRoleFinanceOps})
	if r.IsOk() || code(r) != CodeCannotGrant.Identity {
		t.Fatalf("support minting finance_ops: want cannot-grant, got %v", code(r))
	}
	// a role within its own permissions is fine
	r = k.svc.CreateAdmin(context.Background(), superPrincipal(sup), CreateAdminReq{Email: "ro@servd.test", Role: auth.AdminRoleReadOnly})
	if !r.IsOk() {
		t.Fatalf("support creating read_only should work, got %v", code(r))
	}
}

func TestUpdateAdmin_SupportCannotSelfPromote(t *testing.T) {
	k := newKit()
	sup := addOp(k, "support@servd.test", auth.AdminRoleSupport, true)
	super := auth.AdminRoleSuper
	r := k.svc.UpdateAdmin(context.Background(), superPrincipal(sup), sup.ID, UpdateAdminReq{Role: &super})
	if r.IsOk() || code(r) != CodeSelfChange.Identity {
		t.Fatalf("self-promotion: want self-change, got ok=%v code=%v", r.IsOk(), code(r))
	}
	if k.repo.byID[sup.ID].Role != auth.AdminRoleSupport {
		t.Fatalf("role must be unchanged")
	}
}

func TestUpdateAdmin_SupportCannotTouchSuperAdmin(t *testing.T) {
	k := newKit()
	sup := addOp(k, "support@servd.test", auth.AdminRoleSupport, true)
	boss := addOp(k, "boss@servd.test", auth.AdminRoleSuper, true)
	off := false
	r := k.svc.UpdateAdmin(context.Background(), superPrincipal(sup), boss.ID, UpdateAdminReq{Active: &off})
	if r.IsOk() || code(r) != CodeCannotGrant.Identity {
		t.Fatalf("support deactivating a super admin: want cannot-grant, got ok=%v code=%v", r.IsOk(), code(r))
	}
	ro := auth.AdminRoleReadOnly
	r = k.svc.UpdateAdmin(context.Background(), superPrincipal(sup), boss.ID, UpdateAdminReq{Role: &ro})
	if r.IsOk() || code(r) != CodeCannotGrant.Identity {
		t.Fatalf("support demoting a super admin: want cannot-grant, got %v", code(r))
	}
}

func TestUpdateAdmin_SuperCannotDeactivateSelf(t *testing.T) {
	k := newKit()
	a := addOp(k, "a@servd.test", auth.AdminRoleSuper, true)
	addOp(k, "b@servd.test", auth.AdminRoleSuper, true)
	off := false
	r := k.svc.UpdateAdmin(context.Background(), superPrincipal(a), a.ID, UpdateAdminReq{Active: &off})
	if r.IsOk() || code(r) != CodeSelfChange.Identity {
		t.Fatalf("self-deactivation: want self-change, got %v", code(r))
	}
}

func TestUpdateAdmin_LastSuperAdminIsProtected(t *testing.T) {
	k := newKit()
	only := addOp(k, "only@servd.test", auth.AdminRoleSuper, true)
	caller := Principal{AdminID: uuid.New(), Role: auth.AdminRoleSuper, Perms: auth.AdminRolePerms(auth.AdminRoleSuper)} // e.g. a stale session
	off := false
	r := k.svc.UpdateAdmin(context.Background(), caller, only.ID, UpdateAdminReq{Active: &off})
	if r.IsOk() || code(r) != CodeLastSuperAdmin.Identity {
		t.Fatalf("deactivating the last super admin: want last-super-admin, got ok=%v code=%v", r.IsOk(), code(r))
	}
}

func TestUpdateAdmin_SuperMayManageOthers(t *testing.T) {
	k := newKit()
	a := addOp(k, "a@servd.test", auth.AdminRoleSuper, true)
	b := addOp(k, "b@servd.test", auth.AdminRoleSuper, true)
	ro := auth.AdminRoleReadOnly
	r := k.svc.UpdateAdmin(context.Background(), superPrincipal(a), b.ID, UpdateAdminReq{Role: &ro})
	if !r.IsOk() {
		t.Fatalf("a super admin demoting another (two supers exist) should work, got %v", code(r))
	}
}

var opRoles = map[*fakeRepo]map[string]db.OperatorRole{}

func (f *fakeRepo) roles() map[string]db.OperatorRole {
	if opRoles[f] == nil {
		opRoles[f] = map[string]db.OperatorRole{}
	}
	return opRoles[f]
}
func (f *fakeRepo) ListOperatorRoles(_ context.Context) ([]db.OperatorRole, error) {
	var out []db.OperatorRole
	for _, r := range f.roles() {
		out = append(out, r)
	}
	return out, nil
}
func (f *fakeRepo) GetOperatorRole(_ context.Context, key string) (db.OperatorRole, bool, error) {
	r, ok := f.roles()[key]
	return r, ok, nil
}
func (f *fakeRepo) UpsertOperatorRole(_ context.Context, p db.UpsertOperatorRoleParams) (db.OperatorRole, error) {
	r := db.OperatorRole{Key: p.Key, Name: p.Name, Permissions: p.Permissions, Builtin: p.Builtin, TemplateVersion: p.TemplateVersion}
	f.roles()[p.Key] = r
	return r, nil
}
func (f *fakeRepo) InsertOperatorRoleIfMissing(_ context.Context, key, name string, perms []string, _ int) error {
	if _, ok := f.roles()[key]; !ok {
		f.roles()[key] = db.OperatorRole{Key: key, Name: name, Permissions: perms, Builtin: true}
	}
	return nil
}

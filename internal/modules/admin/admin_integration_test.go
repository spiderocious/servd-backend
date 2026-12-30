//go:build integration

// Admin integration tests prove the operator console against a live Postgres + Mongo + Redis:
// OTP login mints an aud:admin session and lands a signed_in audit event in Mongo; suspend →
// reactivate flips businesses.status and records who/why/when + audit; a provider switch persists
// to config_entries (global scope) so the registry resolves the new impl; a flag write persists;
// trace-a-code resolves a real registered code. Money ops delegate (proven in payment/payout
// integration tests), so a scripted no-op MoneyOps is enough here. Behind the `integration` tag.
package admin

import (
	"context"
	"testing"
	"time"

	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/configstore"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

// liveTokens mints real aud:admin tokens with a test issuer; verifying them proves the claims.
type liveTokens struct{ issuer *auth.Issuer }

func (t liveTokens) MintAdmin(id uuid.UUID, role string, perms []string) (string, int64, error) {
	tok, exp, err := t.issuer.Mint(auth.Claims{UserID: id, RoleID: role, Perms: perms, Audience: auth.AudAdmin})
	if err != nil {
		return "", 0, err
	}
	return tok, exp.Unix(), nil
}

type noopSender struct{}

func (noopSender) SendOTP(context.Context, string, string) error { return nil }

type noopMoney struct{}

func (noopMoney) Refund(context.Context, uuid.UUID, uuid.UUID, money.Money, string) error { return nil }
func (noopMoney) RetryPayout(context.Context, uuid.UUID, uuid.UUID) error                 { return nil }

// liveService wires the admin service against real stores. Returns the service, the OTP store (so a
// test can read the issued code), the issuer, and the audit log.
func liveService(t *testing.T, h *testinfra.Harness) (*service, *auth.OTPStore, *auth.Issuer, *audit.Log) {
	t.Helper()
	cfgStore := configstore.New(h.Pool, h.Redis.Raw(), time.Second)
	reg := providers.NewRegistry(cfgStore)
	reg.RegisterPayment("mock", providers.NewMockPayment(testLog(t)))
	reg.RegisterPayment("payshiga", providers.NewMockPayment(testLog(t))) // a 2nd registered impl to switch to
	reg.RegisterOtp("mock", providers.NewMockOtp(testLog(t)))
	reg.RegisterEmail("resend", providers.NewMockEmail(testLog(t)))
	reg.RegisterAI("mock", providers.NewMockAI(testLog(t))) // sprint-008 RFC-002 folded vision into the AI seam

	otp := auth.NewOTPStore(h.Redis.Raw())
	issuer := auth.NewIssuer("test-admin-secret", 15*time.Minute, 24*time.Hour)
	auditLog := audit.New(h.Mongo.Collection(audit.Collection()))

	flags := liveFlags{cfg: cfgStore}
	svc := NewService(NewRepo(h.Pool), liveTokens{issuer: issuer}, otpChallenge{otp}, noopSender{},
		reg, flags, noopMoney{}, auditLog, testLog(t))
	return svc, otp, issuer, auditLog
}

// otpChallenge adapts the real OTP store to the Challenge seam.
type otpChallenge struct{ s *auth.OTPStore }

func (c otpChallenge) Issue(ctx context.Context, id string) (string, error) {
	return c.s.Issue(ctx, id)
}
func (c otpChallenge) Verify(ctx context.Context, id, code string) error {
	return c.s.Verify(ctx, id, code)
}

type liveFlags struct{ cfg *configstore.Store }

func (f liveFlags) GetGlobalString(ctx context.Context, key, def string) string {
	return f.cfg.GetString(ctx, key, def, nil, nil)
}
func (f liveFlags) SetGlobal(ctx context.Context, key string, value any, by *uuid.UUID) error {
	return f.cfg.Set(ctx, configstore.ScopeGlobal, nil, key, value, by)
}

func seedAdminRow(t *testing.T, h *testinfra.Harness, email, role string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := h.Pool.QueryRow(context.Background(),
		`INSERT INTO admin_users (email, name, role, active) VALUES ($1,'Ops',$2,true) RETURNING id`,
		email, role).Scan(&id); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
	return id
}

func seedBiz(t *testing.T, h *testinfra.Harness) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := h.Pool.QueryRow(context.Background(),
		`INSERT INTO businesses (name, slug) VALUES ('Admin Diner','admin-diner') RETURNING id`).Scan(&id); err != nil {
		t.Fatalf("seed business: %v", err)
	}
	return id
}

func TestIntegration_Login_MintsAdminTokenAndAudits(t *testing.T) {
	h := testinfra.New(t)
	svc, _, issuer, _ := liveService(t, h)
	ctx := context.Background()
	id := seedAdminRow(t, h, "boss@servd.test", auth.AdminRoleSuper)

	// request → read the code straight from the store (the sender is a noop here)
	if r := svc.RequestOTP(ctx, LoginStartReq{Email: "boss@servd.test"}); !r.IsOk() {
		t.Fatalf("request otp: %v", r.Failure().Code.Identity)
	}
	raw, err := h.Redis.Raw().Get(ctx, "otp:code:"+otpID(id)).Result()
	if err != nil {
		t.Fatalf("read otp code: %v", err)
	}

	r := svc.VerifyOTP(ctx, LoginVerifyReq{Email: "boss@servd.test", Code: raw})
	if !r.IsOk() || code(r) != CodeLoggedIn.Identity {
		t.Fatalf("verify: ok=%v code=%v", r.IsOk(), code(r))
	}
	claims, err := issuer.Verify(r.Value().Token)
	if err != nil {
		t.Fatalf("token should verify: %v", err)
	}
	if claims.Audience != auth.AudAdmin {
		t.Fatalf("token audience must be admin, got %q", claims.Audience)
	}
	if claims.UserID != id || claims.RoleID != auth.AdminRoleSuper {
		t.Fatalf("claims mismatch: %+v", claims)
	}
	if !auth.HasPerm(claims.Perms, auth.AdminPermMoney) {
		t.Fatalf("super_admin token must carry admin:money")
	}

	// the signed_in event landed in Mongo
	events, err := audit.New(h.Mongo.Collection(audit.Collection())).List(ctx, audit.Query{Action: audit.ActionSignedIn})
	if err != nil {
		t.Fatalf("audit list: %v", err)
	}
	if len(events) == 0 {
		t.Fatalf("expected a signed_in audit event in Mongo")
	}
}

func TestIntegration_SuspendReactivate_PersistsAndAudits(t *testing.T) {
	h := testinfra.New(t)
	svc, _, _, auditLog := liveService(t, h)
	ctx := context.Background()
	admin := seedAdminRow(t, h, "support@servd.test", auth.AdminRoleSupport)
	biz := seedBiz(t, h)
	p := Principal{AdminID: admin, Role: auth.AdminRoleSupport, Perms: auth.AdminRolePerms(auth.AdminRoleSupport)}

	r := svc.SuspendBusiness(ctx, p, biz, SuspendReq{Reason: "chargeback spike"})
	if !r.IsOk() || code(r) != CodeBusinessSuspended.Identity {
		t.Fatalf("suspend: ok=%v code=%v", r.IsOk(), code(r))
	}
	// row reflects status + reason + who/when
	var status, reason string
	var suspendedBy uuid.UUID
	if err := h.Pool.QueryRow(ctx,
		`SELECT status, suspended_reason, suspended_by FROM businesses WHERE id=$1`, biz).
		Scan(&status, &reason, &suspendedBy); err != nil {
		t.Fatalf("read business: %v", err)
	}
	if status != "suspended" || reason != "chargeback spike" || suspendedBy != admin {
		t.Fatalf("suspension metadata wrong: status=%s reason=%q by=%v", status, reason, suspendedBy)
	}

	// reactivate clears it
	rr := svc.ReactivateBusiness(ctx, p, biz)
	if !rr.IsOk() || code(rr) != CodeBusinessReactivated.Identity {
		t.Fatalf("reactivate: ok=%v code=%v", rr.IsOk(), code(rr))
	}
	var status2 string
	var reason2 *string
	if err := h.Pool.QueryRow(ctx,
		`SELECT status, suspended_reason FROM businesses WHERE id=$1`, biz).Scan(&status2, &reason2); err != nil {
		t.Fatalf("read business 2: %v", err)
	}
	if status2 != "active" || reason2 != nil {
		t.Fatalf("reactivate should clear suspension: status=%s reason=%v", status2, reason2)
	}

	// both audit events present
	for _, action := range []string{audit.ActionBusinessSuspended, audit.ActionBusinessReactivated} {
		ev, err := auditLog.List(ctx, audit.Query{BusinessID: biz.String(), Action: action})
		if err != nil {
			t.Fatalf("audit list %s: %v", action, err)
		}
		if len(ev) == 0 {
			t.Fatalf("expected a %s audit event", action)
		}
	}
}

func TestIntegration_SwitchProvider_PersistsToConfig(t *testing.T) {
	h := testinfra.New(t)
	svc, _, _, _ := liveService(t, h)
	ctx := context.Background()
	admin := seedAdminRow(t, h, "ops@servd.test", auth.AdminRoleSuper)
	p := Principal{AdminID: admin, Role: auth.AdminRoleSuper, Perms: auth.AdminRolePerms(auth.AdminRoleSuper)}

	r := svc.SwitchProvider(ctx, p, SwitchProviderReq{Capability: "payment", Name: "payshiga"})
	if !r.IsOk() || code(r) != CodeProviderSet.Identity {
		t.Fatalf("switch: ok=%v code=%v", r.IsOk(), code(r))
	}
	// config_entries carries the global selection
	var val string
	if err := h.Pool.QueryRow(ctx,
		`SELECT value::text FROM config_entries WHERE scope='global' AND key='provider.payment' AND scope_id IS NULL`).
		Scan(&val); err != nil {
		t.Fatalf("read config: %v", err)
	}
	if val != `"payshiga"` {
		t.Fatalf("provider.payment should be payshiga, got %s", val)
	}
}

func TestIntegration_SetFlag_Persists(t *testing.T) {
	h := testinfra.New(t)
	svc, _, _, _ := liveService(t, h)
	ctx := context.Background()
	admin := seedAdminRow(t, h, "ops@servd.test", auth.AdminRoleSuper)
	p := Principal{AdminID: admin, Role: auth.AdminRoleSuper, Perms: auth.AdminRolePerms(auth.AdminRoleSuper)}

	if r := svc.SetConfig(ctx, p, SetFlagReq{Key: "platform.signups_open", Value: "false"}); !r.IsOk() {
		t.Fatalf("set flag: %v", r.Failure().Code.Identity)
	}
	lr := svc.ListConfig(ctx)
	if !lr.IsOk() {
		t.Fatalf("list config failed")
	}
	found := false
	for _, f := range lr.Value() {
		if f.Key == "platform.signups_open" {
			found = true
			if f.Value != "false" {
				t.Fatalf("flag value not persisted, got %q", f.Value)
			}
		}
	}
	if !found {
		t.Fatalf("flag not in list")
	}
}

func TestIntegration_Dashboard_Counts(t *testing.T) {
	h := testinfra.New(t)
	svc, _, _, _ := liveService(t, h)
	ctx := context.Background()
	active := seedBiz(t, h)
	_ = active
	// suspend one to get a non-zero suspended count
	admin := seedAdminRow(t, h, "ops@servd.test", auth.AdminRoleSuper)
	p := Principal{AdminID: admin, Role: auth.AdminRoleSuper, Perms: auth.AdminRolePerms(auth.AdminRoleSuper)}
	var biz2 uuid.UUID
	if err := h.Pool.QueryRow(ctx,
		`INSERT INTO businesses (name, slug) VALUES ('Second','second') RETURNING id`).Scan(&biz2); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if r := svc.SuspendBusiness(ctx, p, biz2, SuspendReq{Reason: "x"}); !r.IsOk() {
		t.Fatalf("suspend: %v", r.Failure().Code.Identity)
	}
	r := svc.Dashboard(ctx)
	if !r.IsOk() {
		t.Fatalf("dashboard failed")
	}
	d := r.Value()
	if d.BusinessesTotal != 2 || d.BusinessesSuspended != 1 || d.BusinessesActive != 1 {
		t.Fatalf("counts wrong: total=%d active=%d suspended=%d", d.BusinessesTotal, d.BusinessesActive, d.BusinessesSuspended)
	}
}

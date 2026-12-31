package identity

import (
	"context"
	"testing"
	"time"

	"servd/backend/internal/platform/auth"

	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
)

func acctSvc() (*service, *fakeRepo) {
	repo := newFakeRepo()
	return newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{}), repo
}

// --- #1 change password ---

func TestChangePassword_FirstSetThenRotate(t *testing.T) {
	svc, repo := acctSvc()
	uid := uuid.New()

	// OTP-only account (no credentials row): first password set needs no `current`.
	r := svc.ChangePassword(context.Background(), uid, ChangePasswordInput{Next: "correct horse battery"})
	if !r.IsOk() || r.SuccessCode().Identity != CodePasswordChanged.Identity {
		t.Fatalf("first set failed: %+v", r.Failure())
	}
	if repo.creds[uid].PasswordHash == nil || !auth.VerifySecret("correct horse battery", *repo.creds[uid].PasswordHash) {
		t.Fatal("password not stored/hashed correctly")
	}

	// now a wrong current is rejected
	wrong := svc.ChangePassword(context.Background(), uid, ChangePasswordInput{Current: "nope", Next: "another good one"})
	if wrong.IsOk() || wrong.Failure().Code.Identity != CodeWrongPassword.Identity {
		t.Fatalf("want wrong-password, got %+v", wrong.Failure())
	}

	// correct current rotates
	ok := svc.ChangePassword(context.Background(), uid, ChangePasswordInput{Current: "correct horse battery", Next: "the next good one"})
	if !ok.IsOk() {
		t.Fatalf("rotate failed: %+v", ok.Failure())
	}
	if !auth.VerifySecret("the next good one", *repo.creds[uid].PasswordHash) {
		t.Fatal("password not rotated")
	}
}

func TestChangePassword_RejectsWeak(t *testing.T) {
	svc, _ := acctSvc()
	r := svc.ChangePassword(context.Background(), uuid.New(), ChangePasswordInput{Next: "short"})
	if r.IsOk() || r.Failure().Code.Identity != CodeWeakPassword.Identity {
		t.Fatalf("want weak-password, got %+v", r.Failure())
	}
}

// --- #2 2FA (TOTP) ---

func TestTotp_FullLifecycle(t *testing.T) {
	svc, repo := acctSvc()
	uid := uuid.New()

	// status: off to start
	if svc.TwoFactorStatus(context.Background(), uid).Value().Enabled {
		t.Fatal("2FA should start off")
	}

	// enrol → stages a secret, NOT yet enabled
	enrol := svc.EnrolTotp(context.Background(), uid, "owner@shop.com")
	if !enrol.IsOk() || enrol.Value().Secret == "" || enrol.Value().ProvisioningURI == "" {
		t.Fatalf("enrol failed: %+v", enrol.Failure())
	}
	if svc.TwoFactorStatus(context.Background(), uid).Value().Enabled {
		t.Fatal("2FA must NOT be enabled until a code is verified")
	}
	secret := enrol.Value().Secret

	// verify with a WRONG code → rejected, still not enabled
	bad := svc.VerifyTotp(context.Background(), uid, "000000")
	if bad.IsOk() || bad.Failure().Code.Identity != CodeTotpWrong.Identity {
		t.Fatalf("want totp-wrong, got %+v", bad.Failure())
	}

	// verify with a REAL code → enabled, returns backup codes
	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	okv := svc.VerifyTotp(context.Background(), uid, code)
	if !okv.IsOk() || okv.SuccessCode().Identity != CodeTotpEnabled.Identity {
		t.Fatalf("verify failed: %+v", okv.Failure())
	}
	codes := okv.Value().BackupCodes
	if len(codes) != backupCodeN {
		t.Fatalf("want %d backup codes, got %d", backupCodeN, len(codes))
	}
	// stored codes are HASHES, not plaintext
	for i, h := range repo.creds[uid].BackupCodes {
		if h == codes[i] {
			t.Fatal("backup codes must be stored hashed, not in plaintext")
		}
		if !auth.VerifySecret(codes[i], h) {
			t.Fatal("stored hash must verify against its plaintext code")
		}
	}
	st := svc.TwoFactorStatus(context.Background(), uid).Value()
	if !st.Enabled || st.BackupCodesLeft != backupCodeN {
		t.Fatalf("status after enable wrong: %+v", st)
	}

	// re-verify (already enabled) is not an enrolment step
	if re := svc.VerifyTotp(context.Background(), uid, code); re.IsOk() {
		t.Fatal("verify should fail once already enabled")
	}

	// disable with a backup code (proof) → off
	dis := svc.DisableTotp(context.Background(), uid, codes[0])
	if !dis.IsOk() || dis.SuccessCode().Identity != CodeTotpDisabled.Identity {
		t.Fatalf("disable failed: %+v", dis.Failure())
	}
	if svc.TwoFactorStatus(context.Background(), uid).Value().Enabled {
		t.Fatal("2FA should be off after disable")
	}
}

func TestTotp_VerifyWithoutEnrolFails(t *testing.T) {
	svc, _ := acctSvc()
	r := svc.VerifyTotp(context.Background(), uuid.New(), "123456")
	if r.IsOk() || r.Failure().Code.Identity != CodeTotpNotEnrolling.Identity {
		t.Fatalf("want totp-not-enrolling, got %+v", r.Failure())
	}
}

func TestTotp_DisableWithWrongCodeFails(t *testing.T) {
	svc, _ := acctSvc()
	uid := uuid.New()
	secret := svc.EnrolTotp(context.Background(), uid, "x@y.com").Value().Secret
	code, _ := totp.GenerateCode(secret, time.Now())
	svc.VerifyTotp(context.Background(), uid, code) // enable

	bad := svc.DisableTotp(context.Background(), uid, "000000")
	if bad.IsOk() || bad.Failure().Code.Identity != CodeTotpWrong.Identity {
		t.Fatalf("want totp-wrong on disable, got %+v", bad.Failure())
	}
	if !svc.TwoFactorStatus(context.Background(), uid).Value().Enabled {
		t.Fatal("2FA must stay ON when the disable proof is wrong")
	}
}

// --- #4 sessions ---

func TestSessions_ListMarksCurrentAndRevokes(t *testing.T) {
	svc, repo := acctSvc()
	uid, biz := uuid.New(), uuid.New()
	s1, _ := repo.CreateSession(context.Background(), NewSession{UserID: uid, BusinessID: biz, RefreshHash: "h1"})
	s2, _ := repo.CreateSession(context.Background(), NewSession{UserID: uid, BusinessID: biz, RefreshHash: "h2"})
	// a session for a DIFFERENT user that must never appear
	other, _ := repo.CreateSession(context.Background(), NewSession{UserID: uuid.New(), BusinessID: biz, RefreshHash: "h3"})

	list := svc.ListSessions(context.Background(), uid, s1.ID.String())
	if !list.IsOk() {
		t.Fatalf("list failed: %+v", list.Failure())
	}
	rows := list.Value()
	if len(rows) != 2 {
		t.Fatalf("want 2 own sessions, got %d", len(rows))
	}
	var sawCurrent bool
	for _, r := range rows {
		if r.ID == other.ID.String() {
			t.Fatal("another user's session leaked into the list")
		}
		if r.ID == s1.ID.String() && r.Current {
			sawCurrent = true
		}
		if r.ID == s2.ID.String() && r.Current {
			t.Fatal("non-current session marked current")
		}
	}
	if !sawCurrent {
		t.Fatal("current session not marked")
	}

	// revoke s2 (owned) → gone
	if r := svc.RevokeSession(context.Background(), uid, s2.ID); !r.IsOk() {
		t.Fatalf("revoke own session failed: %+v", r.Failure())
	}
	if _, still := repo.sessions[s2.ID]; still {
		t.Fatal("s2 should be revoked/removed")
	}

	// revoking another user's session id → not found (no cross-user revoke)
	if r := svc.RevokeSession(context.Background(), uid, other.ID); r.IsOk() || r.Failure().Code.Identity != CodeSessionNotFound.Identity {
		t.Fatalf("want session-not-found for a foreign id, got %+v", r.Failure())
	}
	if _, still := repo.sessions[other.ID]; !still {
		t.Fatal("another user's session must NOT be revoked")
	}
}

func TestDeviceLabel_Parsing(t *testing.T) {
	cases := map[string]string{
		"": "",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605 Version/17.0 Mobile/15E Safari/604": "iPhone · Safari",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537 (KHTML) Chrome/120.0 Safari/537":           "Mac · Chrome",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537 Chrome/120 Safari/537 Edg/120":                   "Windows PC · Edge",
		"Mozilla/5.0 (X11; Linux x86_64; rv:121.0) Gecko/20100101 Firefox/121.0":                                    "Linux · Firefox",
		"curl/8.4.0": "", // no device, no browser → blank (UI shows nothing)
	}
	for ua, want := range cases {
		if got := deviceLabel(ua); got != want {
			t.Errorf("deviceLabel(%q) = %q, want %q", ua, got, want)
		}
	}
}

func TestSessions_ViewCarriesDeviceContext(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{}, stubProviders{})
	uid, biz := uuid.New(), uuid.New()
	// seed a user so the name join resolves
	repo.users[uid] = UserRow{ID: uid, BusinessID: biz, Name: "Adaeze Okafor"}
	label, ip, loc := "MacBook Pro · Chrome", "102.89.1.1", "Lagos, NG"
	repo.CreateSession(context.Background(), NewSession{UserID: uid, BusinessID: biz, RefreshHash: "h", DeviceLabel: &label, IP: &ip, Location: &loc})

	rows := svc.ListSessions(context.Background(), uid, "").Value()
	if len(rows) != 1 {
		t.Fatalf("want 1 session, got %d", len(rows))
	}
	r := rows[0]
	if r.DeviceLabel == nil || *r.DeviceLabel != label {
		t.Fatalf("deviceLabel not surfaced: %+v", r.DeviceLabel)
	}
	if r.Location == nil || *r.Location != loc {
		t.Fatalf("location not surfaced: %+v", r.Location)
	}
	if r.UserName != "Adaeze Okafor" {
		t.Fatalf("user name not joined: %q", r.UserName)
	}
}

func TestSessions_RevokeOthersKeepsCurrent(t *testing.T) {
	svc, repo := acctSvc()
	uid, biz := uuid.New(), uuid.New()
	cur, _ := repo.CreateSession(context.Background(), NewSession{UserID: uid, BusinessID: biz, RefreshHash: "c"})
	repo.CreateSession(context.Background(), NewSession{UserID: uid, BusinessID: biz, RefreshHash: "o1"})
	repo.CreateSession(context.Background(), NewSession{UserID: uid, BusinessID: biz, RefreshHash: "o2"})

	r := svc.RevokeOtherSessions(context.Background(), uid, cur.ID.String())
	if !r.IsOk() {
		t.Fatalf("revoke-others failed: %+v", r.Failure())
	}
	left := svc.ListSessions(context.Background(), uid, cur.ID.String()).Value()
	if len(left) != 1 || left[0].ID != cur.ID.String() {
		t.Fatalf("only the current session should remain, got %+v", left)
	}
}

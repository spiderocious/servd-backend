//go:build integration

package identity

import (
	"context"
	"testing"
	"time"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
)

// liveOTP is a trivial OTP store for integration tests: it "issues" a fixed code and accepts it.
// The Redis-backed OTPStore is unit-tested elsewhere; here we exercise the real Postgres path.
type liveOTP struct{ code string }

func (o *liveOTP) Issue(ctx context.Context, id string) (string, error) { return o.code, nil }
func (o *liveOTP) Verify(ctx context.Context, id, code string) error {
	if code != o.code {
		return auth.ErrWrongCode
	}
	return nil
}

type stubPR struct{}

func (stubPR) OTP(ctx context.Context) (providers.OtpSender, error)  { return noopSender{}, nil }
func (stubPR) Email(ctx context.Context) (providers.Emailer, error) { return nil, nil }

type noopSender struct{}

func (noopSender) SendOTP(ctx context.Context, to providers.Recipient, code string) error { return nil }
func (noopSender) Name() string                                                           { return "noop" }

func newLiveService(t *testing.T) (*service, *testinfra.Harness) {
	h := testinfra.New(t)
	repo := NewRepo(h.Pool)
	iss := auth.NewIssuer("integration-secret", 15*time.Minute, 30*24*time.Hour)
	svc := NewService(repo, iss, &liveOTP{code: "424242"}, stubPR{})
	return svc, h
}

// TestSignup_RealTx_ProvisionsEverything proves the signup transaction provisions business +
// branch + owner role + user + credentials AND writes the outbox event — all in one tx against a
// real Postgres — and that the data is queryable afterward.
func TestSignup_RealTx_ProvisionsEverything(t *testing.T) {
	svc, h := newLiveService(t)
	ctx := context.Background()

	res := svc.Signup(ctx, SignupInputWithCode{
		SignupInput: SignupInput{BusinessName: "Integration Diner", OwnerName: "Chidi", Email: "chidi@int.test", Type: "restaurant"},
		Code:        "424242",
	})
	if !res.IsOk() {
		t.Fatalf("signup failed: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	bizID := uuid.MustParse(res.Value().User.BusinessID)

	// every row landed
	counts := map[string]int{}
	for tbl, q := range map[string]string{
		"businesses":   `SELECT count(*) FROM businesses WHERE id=$1`,
		"branches":     `SELECT count(*) FROM branches WHERE business_id=$1 AND is_default`,
		"roles":        `SELECT count(*) FROM roles WHERE business_id=$1 AND kind='owner'`,
		"users":        `SELECT count(*) FROM users WHERE business_id=$1`,
		"credentials":  `SELECT count(*) FROM credentials c JOIN users u ON u.id=c.user_id WHERE u.business_id=$1`,
		"outbox":       `SELECT count(*) FROM outbox_events WHERE business_id=$1 AND kind=$2`,
	} {
		var n int
		var err error
		if tbl == "outbox" {
			err = h.Pool.QueryRow(ctx, q, bizID, EventBusinessCreated).Scan(&n)
		} else {
			err = h.Pool.QueryRow(ctx, q, bizID).Scan(&n)
		}
		if err != nil {
			t.Fatalf("%s count: %v", tbl, err)
		}
		counts[tbl] = n
	}
	for tbl, want := range map[string]int{"businesses": 1, "branches": 1, "roles": 1, "users": 1, "credentials": 1, "outbox": 1} {
		if counts[tbl] != want {
			t.Errorf("%s: want %d, got %d", tbl, want, counts[tbl])
		}
	}
}

// TestSignup_EmailUniqueness_RealDB proves a second signup with the same email is rejected and
// leaves no partial second business behind.
func TestSignup_EmailUniqueness_RealDB(t *testing.T) {
	svc, h := newLiveService(t)
	ctx := context.Background()
	in := SignupInputWithCode{SignupInput: SignupInput{BusinessName: "A", OwnerName: "B", Email: "dup@int.test"}, Code: "424242"}

	if r := svc.Signup(ctx, in); !r.IsOk() {
		t.Fatalf("first signup: %s", r.Failure().Code.Identity)
	}
	r := svc.Signup(ctx, in)
	if r.IsOk() || r.Failure().Code.Identity != CodeEmailTaken.Identity {
		t.Fatalf("want email-taken, got %+v", r.Failure())
	}
	var n int
	if err := h.Pool.QueryRow(ctx, `SELECT count(*) FROM businesses`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("expected exactly 1 business (no partial second), got %d", n)
	}
}

// TestTenantIsolation_RealDB proves a user in business A cannot be read through business B's scope.
func TestTenantIsolation_RealDB(t *testing.T) {
	svc, _ := newLiveService(t)
	ctx := context.Background()

	a := svc.Signup(ctx, SignupInputWithCode{SignupInput: SignupInput{BusinessName: "A Co", OwnerName: "Ada", Email: "a@int.test"}, Code: "424242"})
	b := svc.Signup(ctx, SignupInputWithCode{SignupInput: SignupInput{BusinessName: "B Co", OwnerName: "Bisi", Email: "b@int.test"}, Code: "424242"})
	if !a.IsOk() || !b.IsOk() {
		t.Fatal("both signups should succeed")
	}
	aUser := uuid.MustParse(a.Value().User.ID)
	bBiz := uuid.MustParse(b.Value().User.BusinessID)

	// A's user, queried under B's business scope → not found (no cross-tenant read)
	res := svc.GetUser(ctx, bBiz, aUser)
	if res.IsOk() || res.Failure().Code.Identity != CodeUserNotFound.Identity {
		t.Fatalf("cross-tenant read must be not-found, got %+v", res)
	}
}

// TestAccountSecurity_RealDB exercises the #1/#2/#4 credential + session queries against a real
// Postgres: SetPassword, StageTotpSecret/EnableTotp/SetBackupCodes/DisableTotp, and
// ListSessions/RevokeOtherSessions — confirming migrations are applied and the generated SQL runs.
func TestAccountSecurity_RealDB(t *testing.T) {
	svc, h := newLiveService(t)
	ctx := context.Background()

	s := svc.Signup(ctx, SignupInputWithCode{SignupInput: SignupInput{BusinessName: "Sec Co", OwnerName: "Zara", Email: "sec@int.test"}, Code: "424242"})
	if !s.IsOk() {
		t.Fatalf("signup: %s", s.Failure().Code.Identity)
	}
	uid := uuid.MustParse(s.Value().User.ID)
	biz := uuid.MustParse(s.Value().User.BusinessID)

	// #1 password — set then rotate against a live credentials row (signup already made one).
	if r := svc.ChangePassword(ctx, uid, ChangePasswordInput{Next: "first password ok"}); !r.IsOk() {
		t.Fatalf("set password: %+v", r.Failure())
	}
	if r := svc.ChangePassword(ctx, uid, ChangePasswordInput{Current: "wrong", Next: "x"}); r.IsOk() || r.Failure().Code.Identity != CodeWeakPassword.Identity {
		// weak check fires before current-match; prove the ordering holds on the real path too
		t.Fatalf("want weak-password, got %+v", r.Failure())
	}
	if r := svc.ChangePassword(ctx, uid, ChangePasswordInput{Current: "first password ok", Next: "second password ok"}); !r.IsOk() {
		t.Fatalf("rotate password: %+v", r.Failure())
	}
	var ph string
	if err := h.Pool.QueryRow(ctx, `SELECT password_hash FROM credentials WHERE user_id=$1`, uid).Scan(&ph); err != nil {
		t.Fatalf("read password_hash: %v", err)
	}
	if !auth.VerifySecret("second password ok", ph) {
		t.Fatal("stored hash must verify the rotated password")
	}

	// #2 2FA — enrol, verify with a live code, then disable with a backup code.
	enrol := svc.EnrolTotp(ctx, uid, "sec@int.test")
	if !enrol.IsOk() {
		t.Fatalf("enrol: %+v", enrol.Failure())
	}
	code, err := totp.GenerateCode(enrol.Value().Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ver := svc.VerifyTotp(ctx, uid, code)
	if !ver.IsOk() || len(ver.Value().BackupCodes) != backupCodeN {
		t.Fatalf("verify: %+v", ver.Failure())
	}
	if st := svc.TwoFactorStatus(ctx, uid); !st.Value().Enabled {
		t.Fatal("2FA should read enabled from the DB after verify")
	}
	if r := svc.DisableTotp(ctx, uid, ver.Value().BackupCodes[0]); !r.IsOk() {
		t.Fatalf("disable: %+v", r.Failure())
	}
	if st := svc.TwoFactorStatus(ctx, uid); st.Value().Enabled {
		t.Fatal("2FA should be off after disable")
	}

	// #4 sessions — create three more rows (signup already made one), confirm they all list and the
	// chosen one is marked current, then revoke-others keeps ONLY the current one (everything else,
	// the signup session included, is revoked).
	repo := NewRepo(h.Pool)
	var ids []uuid.UUID
	for i := 0; i < 3; i++ {
		row, err := repo.CreateSession(ctx, NewSession{UserID: uid, BusinessID: biz, RefreshHash: uuid.NewString(), ExpiresAt: time.Now().Add(24 * time.Hour)})
		if err != nil {
			t.Fatalf("create session: %v", err)
		}
		ids = append(ids, row.ID)
	}
	// a session created with device context persists + reads back enriched (owner gap d), incl. the
	// user-name join — proving migration 000019's columns and the joined ListSessions query run on PG.
	label, ip, loc := "Integration Mac · Chrome", "102.89.2.2", "Lagos, NG"
	ctxRow, err := repo.CreateSession(ctx, NewSession{UserID: uid, BusinessID: biz, RefreshHash: uuid.NewString(), ExpiresAt: time.Now().Add(24 * time.Hour), DeviceLabel: &label, IP: &ip, Location: &loc})
	if err != nil {
		t.Fatalf("create session with device context: %v", err)
	}
	ids = append(ids, ctxRow.ID)

	keep := ids[0]
	list := svc.ListSessions(ctx, uid, keep.String())
	if !list.IsOk() || len(list.Value()) < 4 {
		t.Fatalf("want at least 4 sessions, got %+v", list)
	}
	var enriched *SessionView
	for i := range list.Value() {
		if list.Value()[i].ID == ctxRow.ID.String() {
			enriched = &list.Value()[i]
		}
	}
	if enriched == nil {
		t.Fatal("device-context session missing from the list")
	}
	if enriched.DeviceLabel == nil || *enriched.DeviceLabel != label || enriched.Location == nil || *enriched.Location != loc {
		t.Fatalf("device context not persisted/read: %+v", enriched)
	}
	if enriched.UserName != "Zara" {
		t.Fatalf("user name join wrong: %q", enriched.UserName)
	}
	var sawCurrent bool
	for _, r := range list.Value() {
		if r.ID == keep.String() {
			sawCurrent = r.Current
		} else if r.Current {
			t.Fatalf("a non-kept session was marked current: %s", r.ID)
		}
	}
	if !sawCurrent {
		t.Fatal("the kept session must be marked current")
	}
	if r := svc.RevokeOtherSessions(ctx, uid, keep.String()); !r.IsOk() {
		t.Fatalf("revoke-others: %+v", r.Failure())
	}
	left := svc.ListSessions(ctx, uid, keep.String())
	if len(left.Value()) != 1 || left.Value()[0].ID != keep.String() {
		t.Fatalf("only the kept session should remain, got %+v", left.Value())
	}
}

// TestStaffBranchSetAndLastSeen_RealDB proves #11 (user_branches join: a multi-branch staff set
// persists and round-trips through the roster) and #8 (login stamps users.last_seen_at) on real
// Postgres — i.e. migrations 000021 + 000022 applied and the new queries run.
func TestStaffBranchSetAndLastSeen_RealDB(t *testing.T) {
	svc, h := newLiveService(t)
	ctx := context.Background()

	s := svc.Signup(ctx, SignupInputWithCode{SignupInput: SignupInput{BusinessName: "Branchy Co", OwnerName: "Ada", Email: "owner@branchy.test"}, Code: "424242"})
	if !s.IsOk() {
		t.Fatalf("signup: %s", s.Failure().Code.Identity)
	}
	biz := uuid.MustParse(s.Value().User.BusinessID)
	repo := NewRepo(h.Pool)

	home, ok, err := repo.GetDefaultBranch(ctx, biz)
	if err != nil || !ok {
		t.Fatalf("default branch: %v (ok=%v)", err, ok)
	}
	lekki, err := repo.CreateBranch(ctx, biz, "Lekki", nil, nil, false)
	if err != nil {
		t.Fatalf("create branch: %v", err)
	}

	role := svc.CreateRole(ctx, biz, RoleInput{Name: "Waiter", Permissions: []string{auth.PermTakeOrders}})
	if !role.IsOk() {
		t.Fatalf("create role: %s", role.Failure().Code.Identity)
	}

	cs := svc.CreateStaff(ctx, biz, StaffInput{
		Name: "Bola", Email: "bola@branchy.test", RoleID: role.Value().ID,
		BranchIDs: []string{lekki.ID.String()},
	})
	if !cs.IsOk() {
		t.Fatalf("create staff: %s / %s", cs.Failure().Code.Identity, cs.Failure().Diagnostic)
	}
	staffID := uuid.MustParse(cs.Value().ID)

	// The join holds exactly {home, lekki} for this staffer.
	var n int
	if err := h.Pool.QueryRow(ctx, `SELECT count(*) FROM user_branches WHERE user_id=$1`, staffID).Scan(&n); err != nil {
		t.Fatalf("count user_branches: %v", err)
	}
	if n != 2 {
		t.Fatalf("want 2 branch rows, got %d", n)
	}

	// The roster reflects the set.
	list := svc.ListStaff(ctx, biz)
	if !list.IsOk() {
		t.Fatalf("list staff: %s", list.Failure().Code.Identity)
	}
	var found bool
	for _, u := range list.Value() {
		if u.Email != nil && *u.Email == "bola@branchy.test" {
			found = true
			got := map[string]bool{}
			for _, b := range u.BranchIDs {
				got[b] = true
			}
			if len(got) != 2 || !got[home.ID.String()] || !got[lekki.ID.String()] {
				t.Fatalf("roster branchIds want {home, lekki}, got %v", u.BranchIDs)
			}
			// #8: never signed in → nil last-active.
			if u.LastSeenAt != nil {
				t.Fatalf("staffer never signed in, lastSeenAt should be nil, got %q", *u.LastSeenAt)
			}
		}
	}
	if !found {
		t.Fatal("staffer missing from roster")
	}

	// The staffer signs in → last_seen_at is stamped; the roster shows it on the next read.
	li := svc.Login(ctx, LoginInput{Email: "bola@branchy.test", Code: "424242"})
	if !li.IsOk() {
		t.Fatalf("staff login: %+v", li.Failure())
	}
	var lastSeen *time.Time
	if err := h.Pool.QueryRow(ctx, `SELECT last_seen_at FROM users WHERE id=$1`, staffID).Scan(&lastSeen); err != nil {
		t.Fatalf("read last_seen_at: %v", err)
	}
	if lastSeen == nil {
		t.Fatal("last_seen_at should be set after login")
	}
}

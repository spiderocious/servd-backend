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

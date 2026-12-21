package identity

import (
	"context"
	"testing"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/otpdelivery"
	"servd/backend/internal/platform/providers"
)

// recordingOtpSender counts sends and remembers the last code, so a test can assert whether an email
// actually went out — the single difference between a known and an unknown login-initiate.
type recordingOtpSender struct {
	sends    int
	lastCode string
	lastAddr string
}

func (r *recordingOtpSender) SendOTP(_ context.Context, to providers.Recipient, code string) error {
	r.sends++
	r.lastCode = code
	r.lastAddr = to.Address
	return nil
}
func (r *recordingOtpSender) Name() string { return "recording" }

// recordingProviders resolves the recording sender.
type recordingProviders struct{ sender *recordingOtpSender }

func (p recordingProviders) OTP(context.Context) (providers.OtpSender, error) { return p.sender, nil }
func (p recordingProviders) Email(context.Context) (providers.Emailer, error) {
	return nil, errNotUsed
}

var errNotUsed = &stubErr{"email not used"}

type stubErr struct{ s string }

func (e *stubErr) Error() string { return e.s }

// newIntentService wires the service with a recording sender so sends are observable.
func newIntentService(repo Repository, otp otpStore) (*service, *recordingOtpSender) {
	rec := &recordingOtpSender{}
	iss := auth.NewIssuer("test-secret", 0, 0)
	return NewService(repo, iss, otp, recordingProviders{sender: rec}), rec
}

// seedLoginAccount creates a business + owner via signup so a login-initiate has a real account to
// find. Returns the owner email that now exists.
func seedLoginAccount(t *testing.T, svc *service, otp *fakeOTP) string {
	t.Helper()
	otp.code = "111111"
	r := svc.Signup(context.Background(), SignupInputWithCode{
		SignupInput: SignupInput{BusinessName: "Jollof Palace", OwnerName: "Ada", Email: "owner@shop.com"},
		Code:        "111111",
	})
	if !r.IsOk() {
		t.Fatalf("seed signup failed: %s", r.Failure().Code.Identity)
	}
	return "owner@shop.com"
}

// TestLoginInitiate_KnownAccount_SendsChallenge: a login-initiate for an existing email issues the
// OTP, actually sends the email, and returns the challenge descriptor.
func TestLoginInitiate_KnownAccount_SendsChallenge(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc, rec := newIntentService(repo, otp)
	email := seedLoginAccount(t, svc, otp)

	res := svc.LoginInitiate(context.Background(), email)
	if !res.IsOk() {
		t.Fatalf("login initiate (known): %s", res.Failure().Code.Identity)
	}
	if res.SuccessCode().Identity != CodeChallengeIssued.Identity {
		t.Fatalf("want %s, got %s", CodeChallengeIssued.Identity, res.SuccessCode().Identity)
	}
	v := res.Value()
	if v.Challenge != "otp" || v.Channel != "email" || v.ExpiresIn != otpTTLSeconds {
		t.Fatalf("challenge view wrong: %+v", v)
	}
	if rec.sends != 1 {
		t.Fatalf("known account must send exactly one email, got %d", rec.sends)
	}
	if rec.lastAddr != email {
		t.Fatalf("sent to %q, want %q", rec.lastAddr, email)
	}
}

// TestLoginInitiate_UnknownAccount_IssuesButDoesNotSend: a login-initiate for an email with no
// account returns the IDENTICAL challenge, issues a code into the store (cooldown parity), but
// sends NO email. This is the stranger-no-OTP fix + the no-enumeration guarantee.
func TestLoginInitiate_UnknownAccount_IssuesButDoesNotSend(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc, rec := newIntentService(repo, otp)

	res := svc.LoginInitiate(context.Background(), "nobody@shop.com")
	if !res.IsOk() {
		t.Fatalf("login initiate (unknown): %s", res.Failure().Code.Identity)
	}
	if res.SuccessCode().Identity != CodeChallengeIssued.Identity {
		t.Fatalf("unknown must still return challenge issued, got %s", res.SuccessCode().Identity)
	}
	if rec.sends != 0 {
		t.Fatalf("unknown account must send NO email, got %d sends", rec.sends)
	}
	// a code was still issued into the store (so cooldown/resend behaves identically to a known one).
	if otp.lastIssued != "nobody@shop.com" {
		t.Fatalf("expected a code issued for the unknown address (cooldown parity), lastIssued=%q", otp.lastIssued)
	}
}

// TestLoginInitiate_NoEnumeration: the response (success code + challenge value) for a known vs an
// unknown email must be byte-identical — only the send differs.
func TestLoginInitiate_NoEnumeration(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc, _ := newIntentService(repo, otp)
	known := seedLoginAccount(t, svc, otp)

	rk := svc.LoginInitiate(context.Background(), known)
	ru := svc.LoginInitiate(context.Background(), "ghost@shop.com")
	if !rk.IsOk() || !ru.IsOk() {
		t.Fatalf("both must be ok: known=%v unknown=%v", rk.IsOk(), ru.IsOk())
	}
	if rk.SuccessCode().Identity != ru.SuccessCode().Identity {
		t.Fatalf("codes differ — enumeration leak: %s vs %s", rk.SuccessCode().Identity, ru.SuccessCode().Identity)
	}
	if rk.Value() != ru.Value() {
		t.Fatalf("challenge views differ — enumeration leak: %+v vs %+v", rk.Value(), ru.Value())
	}
}

// TestLoginInitiate_BadEmail validates before touching the store.
func TestLoginInitiate_BadEmail(t *testing.T) {
	svc, rec := newIntentService(newFakeRepo(), &fakeOTP{})
	res := svc.LoginInitiate(context.Background(), "not-an-email")
	if res.IsOk() || res.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("want validation, got %+v", res.Failure())
	}
	if rec.sends != 0 {
		t.Fatalf("bad email must not send")
	}
}

// TestLoginInitiate_ResendTooSoon maps the store cooldown to the existing resend-too-soon code.
func TestLoginInitiate_ResendTooSoon(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111", issueErr: auth.ErrResendTooSoon}
	svc, _ := newIntentService(repo, otp)
	res := svc.LoginInitiate(context.Background(), "someone@shop.com")
	if res.IsOk() || res.Failure().Code.Identity != CodeOTPResendTooSoon.Identity {
		t.Fatalf("want resend-too-soon, got %+v", res.Failure())
	}
}

// TestSignupInitiate_AlwaysSends: signup-initiate always issues AND sends (a fresh email can't leak).
func TestSignupInitiate_AlwaysSends(t *testing.T) {
	svc, rec := newIntentService(newFakeRepo(), &fakeOTP{code: "222222"})
	res := svc.SignupInitiate(context.Background(), "new@shop.com")
	if !res.IsOk() || res.SuccessCode().Identity != CodeChallengeIssued.Identity {
		t.Fatalf("signup initiate: %+v", res)
	}
	if rec.sends != 1 || rec.lastAddr != "new@shop.com" {
		t.Fatalf("signup must send to the address, sends=%d addr=%q", rec.sends, rec.lastAddr)
	}
}

// TestLoginInitiateThenVerify_EndToEnd: the code issued by initiate is the one that actually logs the
// account in through the existing Login verify path.
func TestLoginInitiateThenVerify_EndToEnd(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc, rec := newIntentService(repo, otp)
	email := seedLoginAccount(t, svc, otp)

	if r := svc.LoginInitiate(context.Background(), email); !r.IsOk() {
		t.Fatalf("initiate: %s", r.Failure().Code.Identity)
	}
	// the code the sender received is what the client would type back.
	li := svc.Login(context.Background(), LoginInput{Email: email, Code: rec.lastCode})
	if !li.IsOk() || li.SuccessCode().Identity != CodeLoggedIn.Identity {
		t.Fatalf("verify after initiate should log in, got %+v", li.Failure())
	}
	if li.Value().Tokens.Access == "" {
		t.Fatal("expected a token pair after verify")
	}
}

// TestLoginInitiateThenVerify_UnknownStaysUnknown: even if a stranger somehow submits a valid code
// (they can't, since none was emailed), the verify still rejects at user lookup — not a login.
func TestLoginInitiateThenVerify_UnknownStaysUnknown(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc, _ := newIntentService(repo, otp)

	if r := svc.LoginInitiate(context.Background(), "ghost@shop.com"); !r.IsOk() {
		t.Fatalf("initiate: %s", r.Failure().Code.Identity)
	}
	// submit the code that WAS issued into the store (fakeOTP.Verify would accept it) — the account
	// still doesn't exist, so login must fail at user-not-found, never mint a token.
	li := svc.Login(context.Background(), LoginInput{Email: "ghost@shop.com", Code: "111111"})
	if li.IsOk() || li.Failure().Code.Identity != CodeUserNotFound.Identity {
		t.Fatalf("unknown account must fail user-not-found even with a valid code, got %+v", li)
	}
}

// fakeQueue records async OTP deliveries (and can fail).
type fakeQueue struct {
	got []string
	err error
}

func (q *fakeQueue) Enqueue(_ context.Context, id, to string, _ otpdelivery.Purpose) error {
	if q.err != nil {
		return q.err
	}
	q.got = append(q.got, id+"|"+to)
	return nil
}

// With a queue configured the request path must ENQUEUE and never call the provider inline.
func TestRequestOTP_AsyncEnqueuesInsteadOfSending(t *testing.T) {
	svc, rec := newIntentService(newFakeRepo(), &fakeOTP{code: "111111"})
	q := &fakeQueue{}
	WithOTPQueue(q)(svc)
	r := svc.RequestOTP(context.Background(), OTPRequestInput{Address: "New@Shop.com"})
	if !r.IsOk() {
		t.Fatalf("expected ok, got %s", r.Failure().Code.Identity)
	}
	if rec.sends != 0 {
		t.Fatalf("provider called inline %d times; must be 0 when queued", rec.sends)
	}
	if len(q.got) != 1 || q.got[0] != "new@shop.com|new@shop.com" {
		t.Fatalf("queue = %v", q.got)
	}
}

func TestRequestOTP_EnqueueFailureSurfacesSendFailed(t *testing.T) {
	svc, _ := newIntentService(newFakeRepo(), &fakeOTP{code: "111111"})
	WithOTPQueue(&fakeQueue{err: context.DeadlineExceeded})(svc)
	r := svc.RequestOTP(context.Background(), OTPRequestInput{Address: "a@shop.com"})
	if r.IsOk() || r.Failure().Code.Identity != CodeOTPSendFailed.Identity {
		t.Fatal("a failed enqueue must surface CodeOTPSendFailed")
	}
}

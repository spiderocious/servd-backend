package otpdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/outbox"
	"servd/backend/internal/platform/providers"
)

type fakeCodes struct {
	code string
	err  error
}

func (f fakeCodes) Peek(context.Context, string) (string, error) { return f.code, f.err }

type fakeOtp struct {
	sent []string
	err  error
}

func (f *fakeOtp) SendOTP(_ context.Context, to providers.Recipient, code string) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, to.Address+":"+code)
	return nil
}
func (f *fakeOtp) Name() string { return "fake" }

type fakeMail struct{ sent []providers.Email }

func (f *fakeMail) SendEmail(_ context.Context, m providers.Email) error {
	f.sent = append(f.sent, m)
	return nil
}
func (f *fakeMail) Name() string { return "fake" }

type fakeResolver struct {
	otp  *fakeOtp
	mail *fakeMail
}

func (r fakeResolver) OTP(context.Context) (providers.OtpSender, error) { return r.otp, nil }
func (r fakeResolver) Email(context.Context) (providers.Emailer, error) { return r.mail, nil }

func event(t *testing.T, p Payload, age time.Duration) outbox.Event {
	t.Helper()
	raw, _ := json.Marshal(p)
	return outbox.Event{Kind: Kind, Payload: raw, CreatedAt: time.Now().Add(-age)}
}

func setup(codes fakeCodes) (*Dispatcher, fakeResolver) {
	r := fakeResolver{otp: &fakeOtp{}, mail: &fakeMail{}}
	return NewDispatcher(codes, r, "https://getservd.io/email", "https://getservd.io", "https://accounts.getservd.io", slog.Default()), r
}

func TestDispatch_SendsLiveCode(t *testing.T) {
	d, r := setup(fakeCodes{code: "123456"})
	if err := d.Dispatch(context.Background(), event(t, Payload{ID: "a@b.com", To: "a@b.com", Purpose: PurposeUser}, time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(r.otp.sent) != 1 || r.otp.sent[0] != "a@b.com:123456" {
		t.Fatalf("sent = %v", r.otp.sent)
	}
}

func TestDispatch_AdminUsesEmailer(t *testing.T) {
	d, r := setup(fakeCodes{code: "654321"})
	if err := d.Dispatch(context.Background(), event(t, Payload{ID: "admin:1", To: "op@servd.io", Purpose: PurposeAdmin}, 0)); err != nil {
		t.Fatal(err)
	}
	if len(r.mail.sent) != 1 || len(r.otp.sent) != 0 {
		t.Fatalf("mail=%d otp=%d", len(r.mail.sent), len(r.otp.sent))
	}
}

func TestDispatch_PayoutAccountUsesEmailerWithOwnWording(t *testing.T) {
	d, r := setup(fakeCodes{code: "246810"})
	if err := d.Dispatch(context.Background(), event(t, Payload{ID: "payout-acct:abc", To: "o@x.com", Purpose: PurposePayoutAccount}, 0)); err != nil {
		t.Fatal(err)
	}
	if len(r.otp.sent) != 0 || len(r.mail.sent) != 1 {
		t.Fatalf("payout-account code must go by email only: mail=%d otp=%d", len(r.mail.sent), len(r.otp.sent))
	}
	m := r.mail.sent[0]
	// Designed payout-confirm template (sprint 019 F4 · email 19): code in both bodies, payout wording,
	// a security warning. Distinct from the admin sign-in email by its subject + body.
	if !strings.Contains(m.Subject, "payout") || !strings.Contains(m.Text, "246810") || !strings.Contains(m.HTML, "246810") {
		t.Fatalf("unexpected email subject/code: %+v", m)
	}
	if !strings.Contains(strings.ToLower(m.Text), "payout") {
		t.Fatalf("payout-confirm email should mention payout: %q", m.Text)
	}
}

func TestDispatch_ProviderFailureIsRetryable(t *testing.T) {
	d, r := setup(fakeCodes{code: "123456"})
	r.otp.err = errors.New("resend 503")
	if err := d.Dispatch(context.Background(), event(t, Payload{ID: "a@b.com", To: "a@b.com", Purpose: PurposeUser}, 0)); err == nil {
		t.Fatal("provider failure must return an error so the outbox retries with backoff")
	}
}

func TestDispatch_RedisFailureIsRetryable(t *testing.T) {
	d, _ := setup(fakeCodes{err: errors.New("redis down")})
	if err := d.Dispatch(context.Background(), event(t, Payload{ID: "a@b.com", To: "a@b.com"}, 0)); err == nil {
		t.Fatal("transient code-read failure must be retried")
	}
}

func TestDispatch_DropsPermanentCases(t *testing.T) {
	cases := map[string]struct {
		codes fakeCodes
		ev    func(*testing.T) outbox.Event
	}{
		"code gone": {fakeCodes{err: auth.ErrNoChallenge}, func(t *testing.T) outbox.Event { return event(t, Payload{ID: "x", To: "a@b.com"}, 0) }},
		"too old":   {fakeCodes{code: "111111"}, func(t *testing.T) outbox.Event { return event(t, Payload{ID: "x", To: "a@b.com"}, 11*time.Minute) }},
		"malformed": {fakeCodes{code: "111111"}, func(t *testing.T) outbox.Event {
			return outbox.Event{Kind: Kind, Payload: []byte(`{}`), CreatedAt: time.Now()}
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			d, r := setup(c.codes)
			if err := d.Dispatch(context.Background(), c.ev(t)); err != nil {
				t.Fatalf("must be dropped (nil), got %v", err)
			}
			if len(r.otp.sent)+len(r.mail.sent) != 0 {
				t.Fatal("nothing should be sent")
			}
		})
	}
}

type recorder struct{ n int }

func (r *recorder) Dispatch(context.Context, outbox.Event) error { r.n++; return nil }

func TestMux_RoutesByKind(t *testing.T) {
	otp, def := &recorder{}, &recorder{}
	m := Mux{OTP: otp, Default: def}
	_ = m.Dispatch(context.Background(), outbox.Event{Kind: Kind})
	_ = m.Dispatch(context.Background(), outbox.Event{Kind: "order.created"})
	if otp.n != 1 || def.n != 1 {
		t.Fatalf("otp=%d default=%d", otp.n, def.n)
	}
}

package providers

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"servd/backend/internal/platform/money"
)

var provTestLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// paystackServer stubs the Paystack API: it records the last request and returns a scripted body.
func paystackServer(t *testing.T, status int, resp any, record *recordedReq) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if record != nil {
			record.method, record.path, record.auth = r.Method, r.URL.RequestURI(), r.Header.Get("Authorization")
			record.body, _ = io.ReadAll(r.Body)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(resp)
	}))
}

type recordedReq struct {
	method, path, auth string
	body               []byte
}

func newTestPaystack(t *testing.T, base string) *paystack {
	t.Helper()
	p, ok := NewPaystack(PaystackConfig{SecretKey: "sk_test_x", WebhookSecret: "whs", BaseURL: base}, provTestLog)
	if !ok {
		t.Fatal("expected paystack to construct with a key")
	}
	return p
}

func TestPaystack_NotRegisteredWithoutKey(t *testing.T) {
	if _, ok := NewPaystack(PaystackConfig{}, provTestLog); ok {
		t.Fatal("paystack must NOT construct without a secret key")
	}
}

func TestPaystack_CreateCharge_BuildsRequestAndParsesURL(t *testing.T) {
	var rec recordedReq
	srv := paystackServer(t, 200, map[string]any{
		"status": true,
		"data":   map[string]any{"authorization_url": "https://checkout.paystack/abc", "reference": "SV-PAY-1"},
	}, &rec)
	defer srv.Close()
	p := newTestPaystack(t, srv.URL)

	res, err := p.CreateCharge(context.Background(), ChargeReq{
		Reference: "SV-PAY-1", Amount: money.New(150000, money.NGN), Email: "g@x.test",
	})
	if err != nil {
		t.Fatalf("CreateCharge: %v", err)
	}
	if res.HostedURL != "https://checkout.paystack/abc" || res.Status != "pending" {
		t.Fatalf("bad charge result: %+v", res)
	}
	if rec.path != "/transaction/initialize" || rec.method != "POST" {
		t.Fatalf("wrong request: %s %s", rec.method, rec.path)
	}
	if rec.auth != "Bearer sk_test_x" {
		t.Fatalf("wrong auth header: %q", rec.auth)
	}
	// amount is sent in kobo (minor units), as an integer
	var sent map[string]any
	_ = json.Unmarshal(rec.body, &sent)
	if sent["amount"].(float64) != 150000 {
		t.Fatalf("amount should be 150000 kobo, got %v", sent["amount"])
	}
}

func TestPaystack_VerifyCharge_MapsStatus(t *testing.T) {
	cases := map[string]string{"success": "successful", "failed": "failed", "ongoing": "pending", "abandoned": "failed"}
	for providerStatus, want := range cases {
		srv := paystackServer(t, 200, map[string]any{
			"status": true,
			"data":   map[string]any{"status": providerStatus, "reference": "SV-PAY-1"},
		}, nil)
		p := newTestPaystack(t, srv.URL)
		res, err := p.VerifyCharge(context.Background(), "SV-PAY-1")
		srv.Close()
		if err != nil {
			t.Fatalf("VerifyCharge(%s): %v", providerStatus, err)
		}
		if res.Status != want {
			t.Fatalf("status %q mapped to %q, want %q", providerStatus, res.Status, want)
		}
	}
}

func TestPaystack_VerifyWebhook_ChecksHMAC(t *testing.T) {
	p := newTestPaystack(t, "http://unused")
	raw := []byte(`{"event":"charge.success","data":{"reference":"SV-PAY-1","amount":150000,"currency":"NGN"}}`)

	// correct signature verifies
	mac := hmac.New(sha512.New, []byte("whs"))
	mac.Write(raw)
	goodSig := hex.EncodeToString(mac.Sum(nil))
	ev, err := p.VerifyWebhook(context.Background(), raw, map[string]string{"X-Paystack-Signature": goodSig})
	if err != nil || !ev.Verified {
		t.Fatalf("valid signature should verify: err=%v verified=%v", err, ev.Verified)
	}
	if ev.Kind != "charge.success" || ev.Reference != "SV-PAY-1" || ev.Amount.Amount() != 150000 {
		t.Fatalf("bad parsed event: %+v", ev)
	}
	// wrong signature fails closed
	bad, _ := p.VerifyWebhook(context.Background(), raw, map[string]string{"X-Paystack-Signature": "deadbeef"})
	if bad.Verified {
		t.Fatal("a bad signature must NOT verify")
	}
	// missing signature fails closed
	none, _ := p.VerifyWebhook(context.Background(), raw, map[string]string{})
	if none.Verified {
		t.Fatal("a missing signature must NOT verify")
	}
}

func TestPaystack_ClientError_NotRetriedAsSuccess(t *testing.T) {
	srv := paystackServer(t, 400, map[string]any{"status": false, "message": "bad"}, nil)
	defer srv.Close()
	p := newTestPaystack(t, srv.URL)
	if _, err := p.VerifyCharge(context.Background(), "x"); err == nil {
		t.Fatal("a 400 must surface as an error, not a silent success")
	}
}

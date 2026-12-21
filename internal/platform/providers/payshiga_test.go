package providers

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"servd/backend/internal/platform/money"
)

func payshigaServer(t *testing.T, status int, resp any, record *recordedReq) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if record != nil {
			record.method, record.path = r.Method, r.URL.RequestURI()
			record.auth = r.Header.Get("api-key")
			record.body, _ = io.ReadAll(r.Body)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(resp)
	}))
}

func newTestPayshiga(t *testing.T, base string) *payshiga {
	t.Helper()
	p, ok := NewPayshiga(PayshigaConfig{APIKey: "sk_x", WebhookSecret: "whs", BaseURL: base}, provTestLog)
	if !ok {
		t.Fatal("expected payshiga to construct with a key")
	}
	return p
}

func TestPayshiga_NotRegisteredWithoutKey(t *testing.T) {
	if _, ok := NewPayshiga(PayshigaConfig{}, provTestLog); ok {
		t.Fatal("payshiga must NOT construct without an api key")
	}
}

func TestPayshiga_CreateCharge_UsesApiKeyHeaderAndLink(t *testing.T) {
	var rec recordedReq
	srv := payshigaServer(t, 200, map[string]any{
		"data": map[string]any{"link": "https://pay.shiga/abc", "reference": "SV-PAY-1", "id": "psg_1"},
	}, &rec)
	defer srv.Close()
	p := newTestPayshiga(t, srv.URL)

	res, err := p.CreateCharge(context.Background(), ChargeReq{Reference: "SV-PAY-1", Amount: money.New(150000, money.NGN), Email: "g@x.test"})
	if err != nil {
		t.Fatalf("CreateCharge: %v", err)
	}
	if res.HostedURL != "https://pay.shiga/abc" || res.Status != "pending" {
		t.Fatalf("bad result: %+v", res)
	}
	if rec.path != "/payments/create/link" || rec.auth != "sk_x" {
		t.Fatalf("payshiga must auth via api-key header + the link endpoint: path=%s auth=%s", rec.path, rec.auth)
	}
}

func TestPayshiga_VerifyCharge_MapsStatus(t *testing.T) {
	cases := map[string]string{"SUCCESS": "successful", "PAID": "successful", "FAILED": "failed", "PROCESSING": "pending"}
	for providerStatus, want := range cases {
		srv := payshigaServer(t, 200, map[string]any{
			"data": map[string]any{"status": providerStatus, "reference": "SV-PAY-1"},
		}, nil)
		p := newTestPayshiga(t, srv.URL)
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

func TestPayshiga_VerifyWebhook_ChecksHMACOverRawBody(t *testing.T) {
	p := newTestPayshiga(t, "http://unused")
	raw := []byte(`{"event":"charge.success","data":{"reference":"SV-PAY-1","amount":150000,"currency":"NGN","status":"SUCCESS"}}`)
	mac := hmac.New(sha512.New, []byte("whs"))
	mac.Write(raw)
	good := hex.EncodeToString(mac.Sum(nil))

	ev, err := p.VerifyWebhook(context.Background(), raw, map[string]string{"x-shiga-signature": good})
	if err != nil || !ev.Verified {
		t.Fatalf("valid signature should verify: err=%v verified=%v", err, ev.Verified)
	}
	if ev.Kind != "charge.success" || ev.Reference != "SV-PAY-1" {
		t.Fatalf("bad parsed event: %+v", ev)
	}
	// tampering with the body invalidates the signature (proves we hash RAW bytes, not re-serialized json)
	tampered := append([]byte{}, raw...)
	tampered[len(tampered)-2] = ' '
	if bad, _ := p.VerifyWebhook(context.Background(), tampered, map[string]string{"x-shiga-signature": good}); bad.Verified {
		t.Fatal("a tampered body must NOT verify against the original signature")
	}
}

func TestPayshiga_ListBanks_AcceptsBareArrayAndEnvelope(t *testing.T) {
	items := []map[string]any{{"id": "1", "bankCode": "044", "bankName": "Access Bank"}, {"id": "2", "bankCode": "058", "bankName": "GTBank"}}
	for name, body := range map[string]any{"bare array": items, "data envelope": map[string]any{"data": items}} {
		var rec recordedReq
		srv := payshigaServer(t, 200, body, &rec)
		got, err := newTestPayshiga(t, srv.URL).ListBanks(context.Background(), "NGN")
		srv.Close()
		if err != nil || len(got) != 2 || got[1].Name != "GTBank" {
			t.Fatalf("%s: got %+v err %v", name, got, err)
		}
		if rec.method != "GET" || rec.path != "/banks?currency=NGN" {
			t.Fatalf("%s: wrong request %s %s", name, rec.method, rec.path)
		}
	}
}

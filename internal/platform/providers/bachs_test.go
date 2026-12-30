package providers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"servd/backend/internal/platform/money"
)

func bachsServer(t *testing.T, status int, resp any, record *recordedReq) *httptest.Server {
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

func newTestBachs(t *testing.T, base string) *bachs {
	t.Helper()
	b, ok := NewBachs(BachsConfig{APIKey: "sk_sandbox_x", ProductID: "prod_servd_order", WebhookSecret: "whsec_s", BaseURL: base}, provTestLog)
	if !ok {
		t.Fatal("expected bachs to construct with key + product id")
	}
	return b
}

func TestBachs_NotRegisteredWithoutKeyOrProduct(t *testing.T) {
	if _, ok := NewBachs(BachsConfig{ProductID: "prod_x"}, provTestLog); ok {
		t.Fatal("bachs must NOT construct without a key")
	}
	if _, ok := NewBachs(BachsConfig{APIKey: "sk_sandbox_x"}, provTestLog); ok {
		t.Fatal("bachs must NOT construct without a product id")
	}
	if _, ok := NewBachs(BachsConfig{APIKey: "sk_sandbox_x", ProductID: "prod_x"}, provTestLog); !ok {
		t.Fatal("bachs SHOULD construct with both key and product id")
	}
}

func TestBachs_BaseFromKeyPrefix(t *testing.T) {
	if got := bachsBaseForKey("sk_live_abc"); got != "https://api.bachs.io" {
		t.Fatalf("live key → %q, want production host", got)
	}
	if got := bachsBaseForKey("sk_sandbox_abc"); got != "https://sandbox-api.bachs.io" {
		t.Fatalf("sandbox key → %q, want sandbox host", got)
	}
	if got := bachsBaseForKey("weird"); got != "https://sandbox-api.bachs.io" {
		t.Fatalf("unknown prefix must default to sandbox, got %q", got)
	}
}

func TestBachs_CreateCharge_BuildsCartWithFixedPriceOverride(t *testing.T) {
	var rec recordedReq
	srv := bachsServer(t, 200, map[string]any{
		"checkout_id": "chk_123", "checkout_url": "https://checkout.bachs.io/c/abc", "status": "open",
	}, &rec)
	defer srv.Close()
	b := newTestBachs(t, srv.URL)

	res, err := b.CreateCharge(context.Background(), ChargeReq{
		Reference: "ORD-1", Amount: money.New(7500000, money.NGN), Email: "g@x.test",
		Metadata: map[string]string{"orderId": "ORD-1"},
	})
	if err != nil {
		t.Fatalf("CreateCharge: %v", err)
	}
	if res.ProviderRef != "chk_123" || res.HostedURL != "https://checkout.bachs.io/c/abc" || res.Status != "pending" {
		t.Fatalf("bad charge result: %+v", res)
	}
	if rec.method != "POST" || rec.path != "/v1/checkout-sessions" {
		t.Fatalf("wrong request: %s %s", rec.method, rec.path)
	}
	if rec.auth != "Bearer sk_sandbox_x" {
		t.Fatalf("wrong auth header: %q", rec.auth)
	}
	var sent struct {
		ProductCart []struct {
			ProductID string `json:"product_id"`
			Quantity  int    `json:"quantity"`
			Pricing   struct {
				PriceType string `json:"price_type"`
				Amount    string `json:"amount"`
			} `json:"pricing"`
		} `json:"product_cart"`
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatalf("decode sent body: %v", err)
	}
	if len(sent.ProductCart) != 1 {
		t.Fatalf("expected one cart item, got %d", len(sent.ProductCart))
	}
	it := sent.ProductCart[0]
	if it.ProductID != "prod_servd_order" || it.Quantity != 1 {
		t.Fatalf("bad cart item: %+v", it)
	}
	// the order total must be a DECIMAL STRING at currency precision, as a fixed-price override
	if it.Pricing.PriceType != "fixed" || it.Pricing.Amount != "75000.00" {
		t.Fatalf("pricing override wrong: %+v (want fixed/75000.00)", it.Pricing)
	}
	if sent.Reference != "ORD-1" {
		t.Fatalf("reference not sent: %q", sent.Reference)
	}
}

func TestBachs_VerifyCharge_MapsStatusAndSurfacesAmount(t *testing.T) {
	// completed → successful, with the verified amount surfaced for the reconcile match
	srv := bachsServer(t, 200, map[string]any{
		"checkout_id": "chk_1", "status": "completed", "amount": "75000.00", "currency": "NGN",
	}, nil)
	b := newTestBachs(t, srv.URL)
	res, err := b.VerifyCharge(context.Background(), "chk_1")
	srv.Close()
	if err != nil {
		t.Fatalf("VerifyCharge: %v", err)
	}
	if res.Status != "successful" {
		t.Fatalf("completed should map to successful, got %q", res.Status)
	}
	if res.Amount.Amount() != 7500000 || res.Amount.Currency() != money.NGN {
		t.Fatalf("verified amount not surfaced: %+v", res.Amount)
	}

	// open → pending, no amount surfaced
	srv2 := bachsServer(t, 200, map[string]any{"checkout_id": "chk_2", "status": "open"}, nil)
	b2 := newTestBachs(t, srv2.URL)
	res2, _ := b2.VerifyCharge(context.Background(), "chk_2")
	srv2.Close()
	if res2.Status != "pending" || !res2.Amount.IsZero() {
		t.Fatalf("open should map to pending with zero amount, got %+v", res2)
	}

	// expired → failed
	srv3 := bachsServer(t, 200, map[string]any{"checkout_id": "chk_3", "status": "expired"}, nil)
	b3 := newTestBachs(t, srv3.URL)
	res3, _ := b3.VerifyCharge(context.Background(), "chk_3")
	srv3.Close()
	if res3.Status != "failed" {
		t.Fatalf("expired should map to failed, got %q", res3.Status)
	}
}

func TestBachs_ClientError_NotRetriedAsSuccess(t *testing.T) {
	srv := bachsServer(t, 400, map[string]any{"error_code": "VALIDATION_ERROR"}, nil)
	defer srv.Close()
	b := newTestBachs(t, srv.URL)
	if _, err := b.VerifyCharge(context.Background(), "chk_x"); err == nil {
		t.Fatal("a 400 must surface as an error, not a silent success")
	}
}

// sign builds a valid V2 header for the given timestamp + body.
func bachsSignV2(secret string, ts int64, raw []byte, extra ...string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(fmt.Sprintf("%d", ts)))
	mac.Write([]byte("."))
	mac.Write(raw)
	sig := hex.EncodeToString(mac.Sum(nil))
	h := fmt.Sprintf("t=%d,v1=%s", ts, sig)
	for _, e := range extra {
		h += ",v1=" + e
	}
	return h
}

func TestBachs_VerifyWebhook_V2Signature(t *testing.T) {
	b := newTestBachs(t, "http://unused")
	raw := []byte(`{"id":"evt_1","type":"collection.succeeded","data":{"checkout_id":"chk_1","reference":"ORD-1","status":"SUCCEEDED","amount":"75000.00","currency":"NGN"}}`)
	now := time.Now().Unix()

	// valid V2 signature verifies and parses
	hdr := bachsSignV2("whsec_s", now, raw)
	ev, err := b.VerifyWebhook(context.Background(), raw, map[string]string{"X-Bachs-Signature-V2": hdr})
	if err != nil || !ev.Verified {
		t.Fatalf("valid V2 signature should verify: err=%v verified=%v", err, ev.Verified)
	}
	if ev.Kind != "charge.success" || ev.Reference != "ORD-1" || ev.ProviderID != "chk_1" {
		t.Fatalf("bad parsed event: %+v", ev)
	}
	if ev.Amount.Amount() != 7500000 {
		t.Fatalf("amount should parse to 7500000 minor, got %d", ev.Amount.Amount())
	}

	// rotation: two v1= candidates, first garbage, second (ours) good → accepts
	hdr2 := bachsSignV2("whsec_s", now, raw, "deadbeef")
	// put the garbage FIRST by rebuilding manually
	mac := hmac.New(sha256.New, []byte("whsec_s"))
	mac.Write([]byte(fmt.Sprintf("%d", now)))
	mac.Write([]byte("."))
	mac.Write(raw)
	good := hex.EncodeToString(mac.Sum(nil))
	rotated := fmt.Sprintf("t=%d,v1=deadbeef,v1=%s", now, good)
	if ev2, _ := b.VerifyWebhook(context.Background(), raw, map[string]string{"X-Bachs-Signature-V2": rotated}); !ev2.Verified {
		t.Fatalf("a matching candidate among several must verify (rotation); header=%q sig=%q", rotated, hdr2)
	}

	// tampered body fails closed
	tampered := []byte(`{"id":"evt_1","type":"collection.succeeded","data":{"amount":"1.00"}}`)
	if bad, _ := b.VerifyWebhook(context.Background(), tampered, map[string]string{"X-Bachs-Signature-V2": hdr}); bad.Verified {
		t.Fatal("a tampered body must NOT verify against the original signature")
	}

	// missing signature fails closed
	if none, _ := b.VerifyWebhook(context.Background(), raw, map[string]string{}); none.Verified {
		t.Fatal("a missing signature must NOT verify")
	}

	// stale timestamp (older than tolerance) fails closed
	stale := bachsSignV2("whsec_s", now-10_000, raw)
	if old, _ := b.VerifyWebhook(context.Background(), raw, map[string]string{"X-Bachs-Signature-V2": stale}); old.Verified {
		t.Fatal("a timestamp outside tolerance must NOT verify (replay guard)")
	}

	// legacy header pair carries the same digest and is accepted as a fallback
	legacySig := good
	if lev, _ := b.VerifyWebhook(context.Background(), raw, map[string]string{
		"X-Bachs-Timestamp": fmt.Sprintf("%d", now), "X-Bachs-Signature": legacySig,
	}); !lev.Verified {
		t.Fatal("the legacy X-Bachs-Signature + X-Bachs-Timestamp pair must verify")
	}
}

func TestBachs_EventMapping(t *testing.T) {
	cases := map[string]string{
		"checkout.completed":   "charge.success",
		"collection.succeeded": "charge.success",
		"checkout.expired":     "charge.failed",
		"collection.failed":    "collection.failed", // non-terminal, poll on
	}
	for in, want := range cases {
		if got := mapBachsEvent(in); got != want {
			t.Fatalf("event %q mapped to %q, want %q", in, got, want)
		}
	}
}

func TestBachs_AmountConversionRoundTrip(t *testing.T) {
	cases := []struct {
		minor int64
		dec   string
	}{
		{0, "0.00"}, {5, "0.05"}, {100, "1.00"}, {150000, "1500.00"}, {7500000, "75000.00"},
	}
	for _, c := range cases {
		got, err := minorToDecimalString(money.New(c.minor, money.NGN))
		if err != nil {
			t.Fatalf("minorToDecimalString(%d): %v", c.minor, err)
		}
		if got != c.dec {
			t.Fatalf("%d minor → %q, want %q", c.minor, got, c.dec)
		}
		back, err := decimalStringToMinor(c.dec, money.NGN)
		if err != nil {
			t.Fatalf("decimalStringToMinor(%q): %v", c.dec, err)
		}
		if back.Amount() != c.minor {
			t.Fatalf("%q → %d minor, want %d", c.dec, back.Amount(), c.minor)
		}
	}
	// lenient parsing: missing / short fractional parts
	for _, in := range []string{"75000", "75000.0", "75000.00"} {
		m, err := decimalStringToMinor(in, money.NGN)
		if err != nil || m.Amount() != 7500000 {
			t.Fatalf("decimalStringToMinor(%q) = %d,%v; want 7500000", in, m.Amount(), err)
		}
	}
	// too much precision is rejected, never silently rounded
	if _, err := decimalStringToMinor("1.005", money.NGN); err == nil {
		t.Fatal("more precision than the currency allows must be rejected")
	}
	// negative amount for a charge is rejected
	if _, err := minorToDecimalString(money.New(-100, money.NGN)); err == nil {
		t.Fatal("a negative charge amount must be rejected")
	}
}

// TestBachs_GuardsRejectMissingRequiredArgs: the sprint-016 methods are now IMPLEMENTED (no longer
// hardcoded "unsupported"), but they guard their required inputs locally — before any HTTP call — so a
// caller that omits a required id fails fast with a clear error rather than sending a malformed request.
// (The success paths are covered by the live-driven + httptest tests; this asserts the input guards.)
func TestBachs_GuardsRejectMissingRequiredArgs(t *testing.T) {
	b := newTestBachs(t, "http://unused") // no server: a guard must trip BEFORE any request
	ctx := context.Background()

	// ChargeAuthorization needs both customer + payment_method ids.
	if _, err := b.ChargeAuthorization(ctx, AuthChargeReq{}); err == nil {
		t.Fatal("ChargeAuthorization must reject missing customer/payment_method ids")
	}
	// CreateCardSetup needs a positive ChargeNow (no zero-amount NGN card save).
	if _, err := b.CreateCardSetup(ctx, CardSetupReq{}); err == nil {
		t.Fatal("CreateCardSetup must reject a zero ChargeNow")
	}
	// Transfer needs a registered destination id.
	if _, err := b.Transfer(ctx, TransferReq{}); err == nil {
		t.Fatal("Transfer must reject a missing destination id")
	}
	// Refund needs both a charge id and a unique reference.
	if _, err := b.Refund(ctx, RefundReq{}); err == nil {
		t.Fatal("Refund must reject a missing charge id")
	}
	if _, err := b.Refund(ctx, RefundReq{ProviderRef: "ch_x"}); err == nil {
		t.Fatal("Refund must reject a missing reference")
	}
	// ResolveAccount for Bachs is NUBAN-shape validation (no server-side enquiry): a malformed number
	// resolves false, a well-formed 10-digit number resolves true (the real name lands at
	// EnsureDestination time).
	if a, _ := b.ResolveAccount(ctx, AccountQuery{AccountNumber: "123"}); a.Resolved {
		t.Fatal("ResolveAccount must not resolve a malformed account number")
	}
	if a, err := b.ResolveAccount(ctx, AccountQuery{AccountNumber: "0123456789"}); err != nil || !a.Resolved {
		t.Fatalf("ResolveAccount must resolve a well-formed NUBAN shape: resolved=%v err=%v", a.Resolved, err)
	}
}

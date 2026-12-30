package providers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"servd/backend/internal/platform/money"
)

// signedBachsEvent signs raw with a valid V2 signature (the test secret "whsec_s") and verifies it
// through the client, returning the parsed event. Fails the test if verification errors.
func signedBachsEvent(t *testing.T, b *bachs, raw []byte) WebhookEvent {
	t.Helper()
	hdr := bachsSignV2("whsec_s", time.Now().Unix(), raw)
	ev, err := b.VerifyWebhook(context.Background(), raw, map[string]string{"X-Bachs-Signature-V2": hdr})
	if err != nil {
		t.Fatalf("VerifyWebhook: %v", err)
	}
	return ev
}

// routeStub is a path-prefix-routed httptest server for the multi-call Bachs methods (CreateCardSetup
// does POST /v1/customers then POST /v1/checkout-sessions; a charge does POST /v1/charges, etc.). Each
// route returns a fixed JSON body + status, and records the last request seen on that route.
type routeStub struct {
	t       *testing.T
	srv     *httptest.Server
	routes  map[string]routeResp
	seen    map[string][]byte // method+" "+path → last body
	seenRaw map[string]string // method+" "+path → raw path (with query)
}
type routeResp struct {
	status int
	body   any
}

func newRouteStub(t *testing.T, routes map[string]routeResp) *routeStub {
	t.Helper()
	rs := &routeStub{t: t, routes: routes, seen: map[string][]byte{}, seenRaw: map[string]string{}}
	rs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		key := r.Method + " " + r.URL.Path
		rs.seen[key] = body
		rs.seenRaw[key] = r.URL.RequestURI()
		// longest-prefix match on the path
		var best string
		for route := range rs.routes {
			parts := strings.SplitN(route, " ", 2)
			if len(parts) != 2 || parts[0] != r.Method {
				continue
			}
			if strings.HasPrefix(r.URL.Path, parts[1]) && len(parts[1]) > len(best) {
				best = route
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if best == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no route"}`))
			return
		}
		resp := rs.routes[best]
		st := resp.status
		if st == 0 {
			st = 200
		}
		w.WriteHeader(st)
		_ = json.NewEncoder(w).Encode(resp.body)
	}))
	t.Cleanup(rs.srv.Close)
	return rs
}
func (rs *routeStub) bodyOf(t *testing.T, methodPath string) map[string]any {
	t.Helper()
	raw, ok := rs.seen[methodPath]
	if !ok {
		t.Fatalf("no request recorded for %q (saw: %v)", methodPath, keysOf(rs.seen))
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode body for %q: %v (raw=%s)", methodPath, err, raw)
	}
	return m
}
func keysOf(m map[string][]byte) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}

// ---- CreateCardSetup ----

func TestBachs_CreateCardSetup_MintsCustomerThenSaveWhilePayCheckout(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"POST /v1/customers":         {body: map[string]any{"customer_id": "cust_abc"}},
		"POST /v1/checkout-sessions": {body: map[string]any{"checkout_id": "chk_1", "checkout_url": "https://pay/chk_1", "status": "open"}},
	})
	b := newTestBachs(t, rs.srv.URL)
	res, err := b.CreateCardSetup(context.Background(), CardSetupReq{
		Reference: "sub-1", Email: "owner@x.com", ChargeNow: money.New(500000, money.NGN), // ₦5000
		Metadata: map[string]string{"subscriptionId": "sub-1", "name": "Jane Owner"},
	})
	if err != nil {
		t.Fatalf("CreateCardSetup: %v", err)
	}
	if res.CustomerRef != "cust_abc" {
		t.Fatalf("CustomerRef = %q, want cust_abc (synchronous)", res.CustomerRef)
	}
	if res.AuthRef != "" {
		t.Fatalf("AuthRef must be empty (pm_ arrives via webhook), got %q", res.AuthRef)
	}
	if res.ChargeStatus != "pending" {
		t.Fatalf("ChargeStatus = %q, want pending", res.ChargeStatus)
	}
	if res.HostedURL != "https://pay/chk_1" {
		t.Fatalf("HostedURL = %q", res.HostedURL)
	}
	// customer request carried the email + name
	cust := rs.bodyOf(t, "POST /v1/customers")
	if cust["email"] != "owner@x.com" || cust["name"] != "Jane Owner" {
		t.Fatalf("customer body wrong: %v", cust)
	}
	// checkout request carried the customer, save_payment_method, and the ChargeNow pricing
	co := rs.bodyOf(t, "POST /v1/checkout-sessions")
	if co["save_payment_method"] != true {
		t.Fatalf("checkout must set save_payment_method:true, got %v", co["save_payment_method"])
	}
	pricing, _ := co["pricing"].(map[string]any)
	if pricing == nil || pricing["amount"] != "5000.00" || pricing["currency"] != "NGN" {
		t.Fatalf("checkout pricing wrong: %v", co["pricing"])
	}
	if cm, _ := co["customer"].(map[string]any); cm == nil || cm["customer_id"] != "cust_abc" {
		t.Fatalf("checkout must reference the minted customer, got %v", co["customer"])
	}
}

func TestBachs_CreateCardSetup_SurfacesProviderErrorCode(t *testing.T) {
	// A 400 on customer-create carrying error_code must propagate so the subscription layer can map a
	// deliverability failure to a clean 422 (sprint 016). ProviderErrorCode must dig the code out even
	// though the Bachs client wraps the error.
	rs := newRouteStub(t, map[string]routeResp{
		"POST /v1/customers": {status: 400, body: map[string]any{
			"error_code": "EMAIL_NOT_DELIVERABLE", "detail": "cannot receive mail",
		}},
	})
	b := newTestBachs(t, rs.srv.URL)
	_, err := b.CreateCardSetup(context.Background(), CardSetupReq{
		Reference: "sub-1", Email: "x@nope.invalid", ChargeNow: money.New(100000, money.NGN),
	})
	if err == nil {
		t.Fatal("expected an error from a 400 customer-create")
	}
	if got := ProviderErrorCode(err); got != "EMAIL_NOT_DELIVERABLE" {
		t.Fatalf("ProviderErrorCode = %q, want EMAIL_NOT_DELIVERABLE (through the wrap)", got)
	}
}

func TestBachs_CreateCardSetup_RejectsZeroChargeNow(t *testing.T) {
	b := newTestBachs(t, "http://unused")
	if _, err := b.CreateCardSetup(context.Background(), CardSetupReq{Reference: "x", ChargeNow: money.Zero(money.NGN)}); err == nil {
		t.Fatal("must reject zero ChargeNow (no zero-amount NGN card save)")
	}
}

// ---- ChargeAuthorization ----

func TestBachs_ChargeAuthorization_OffSessionCharge(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"POST /v1/charges": {body: map[string]any{"payment_id": "ch_99", "status": "succeeded", "amount": "1500.00", "currency": "NGN"}},
	})
	b := newTestBachs(t, rs.srv.URL)
	res, err := b.ChargeAuthorization(context.Background(), AuthChargeReq{
		Reference: "sub-renew-1", CustomerRef: "cust_abc", AuthRef: "pm_xyz", Amount: money.New(150000, money.NGN),
	})
	if err != nil {
		t.Fatalf("ChargeAuthorization: %v", err)
	}
	if res.Status != "successful" || res.ProviderRef != "ch_99" || res.ChargeID != "ch_99" {
		t.Fatalf("result wrong: %+v", res)
	}
	if res.Amount.Amount() != 150000 {
		t.Fatalf("amount surfaced = %d, want 150000", res.Amount.Amount())
	}
	body := rs.bodyOf(t, "POST /v1/charges")
	if body["customer"] != "cust_abc" || body["payment_method"] != "pm_xyz" || body["amount"] != "1500.00" {
		t.Fatalf("charge body wrong: %v", body)
	}
}

func TestBachs_ChargeAuthorization_PendingStaysPending(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"POST /v1/charges": {body: map[string]any{"payment_id": "ch_1", "status": "processing"}},
	})
	b := newTestBachs(t, rs.srv.URL)
	res, _ := b.ChargeAuthorization(context.Background(), AuthChargeReq{Reference: "r", CustomerRef: "c", AuthRef: "p", Amount: money.New(100, money.NGN)})
	if res.Status != "pending" {
		t.Fatalf("processing must map to pending, got %q", res.Status)
	}
}

func TestBachs_ChargeAuthorization_RequiresBothIds(t *testing.T) {
	b := newTestBachs(t, "http://unused")
	if _, err := b.ChargeAuthorization(context.Background(), AuthChargeReq{CustomerRef: "c", Amount: money.New(1, money.NGN)}); err == nil {
		t.Fatal("must require payment_method id")
	}
	if _, err := b.ChargeAuthorization(context.Background(), AuthChargeReq{AuthRef: "p", Amount: money.New(1, money.NGN)}); err == nil {
		t.Fatal("must require customer id")
	}
}

// ---- Refund ----

func TestBachs_Refund_SendsChargeIdReferenceAndParsesRefundId(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"POST /v1/refunds": {body: map[string]any{"refund_id": "rfnd_1", "charge_id": "ch_99", "status": "processing"}},
	})
	b := newTestBachs(t, rs.srv.URL)
	res, err := b.Refund(context.Background(), RefundReq{ProviderRef: "ch_99", Amount: money.New(200000, money.NGN), Reference: "refund-abc"})
	if err != nil {
		t.Fatalf("Refund: %v", err)
	}
	if res.ProviderRef != "rfnd_1" {
		t.Fatalf("must parse refund_id (not id), got %q", res.ProviderRef)
	}
	if res.Status != "successful" {
		t.Fatalf("processing must be a non-failure, got %q", res.Status)
	}
	body := rs.bodyOf(t, "POST /v1/refunds")
	if body["charge_id"] != "ch_99" {
		t.Fatalf("must send charge_id, got %v", body["charge_id"])
	}
	if body["reference"] != "refund-abc" {
		t.Fatalf("must send the required reference, got %v", body["reference"])
	}
	if body["amount"] != "2000.00" {
		t.Fatalf("partial refund must send amount, got %v", body["amount"])
	}
}

func TestBachs_Refund_FullOmitsAmount(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"POST /v1/refunds": {body: map[string]any{"refund_id": "rfnd_2", "status": "succeeded"}},
	})
	b := newTestBachs(t, rs.srv.URL)
	if _, err := b.Refund(context.Background(), RefundReq{ProviderRef: "ch_1", Reference: "r", Amount: money.Zero(money.NGN)}); err != nil {
		t.Fatalf("Refund: %v", err)
	}
	if _, present := rs.bodyOf(t, "POST /v1/refunds")["amount"]; present {
		t.Fatal("a full refund must omit amount")
	}
}

func TestBachs_Refund_FailedStatusIsFailure(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"POST /v1/refunds": {body: map[string]any{"refund_id": "rfnd_3", "status": "failed"}},
	})
	b := newTestBachs(t, rs.srv.URL)
	res, _ := b.Refund(context.Background(), RefundReq{ProviderRef: "ch_1", Reference: "r"})
	if res.Status != "failed" {
		t.Fatalf("failed must map to failed, got %q", res.Status)
	}
}

// ---- payouts: ListBanks / EnsureDestination / Transfer / VerifyTransfer ----

func TestBachs_ListBanks_MapsReferenceBanks(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"GET /v1/reference/banks": {body: map[string]any{"banks": []map[string]any{
			{"code": "058", "name": "GTBank"},
			{"code": "999", "name": ""}, // name empty is fine
			{"code": "", "name": "skip-me"}, // empty code dropped
		}}},
	})
	b := newTestBachs(t, rs.srv.URL)
	banks, err := b.ListBanks(context.Background(), "NGN")
	if err != nil {
		t.Fatalf("ListBanks: %v", err)
	}
	if len(banks) != 2 || banks[0].Code != "058" || banks[0].Name != "GTBank" {
		t.Fatalf("banks mapped wrong: %+v", banks)
	}
	if !strings.Contains(rs.seenRaw["GET /v1/reference/banks"], "country=NG") {
		t.Fatalf("NGN must map to country=NG, got %q", rs.seenRaw["GET /v1/reference/banks"])
	}
}

func TestBachs_EnsureDestination_CreatesAndResolvesInOneCall(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"POST /v1/payouts/destinations": {body: map[string]any{
			"id": "pd_1", "account_name": "ADENIJI ADEWALE", "status": "approved", "is_usable": true,
		}},
	})
	b := newTestBachs(t, rs.srv.URL)
	dest, err := b.EnsureDestination(context.Background(), DestinationQuery{BankCode: "058", AccountNumber: "0424170849", Currency: "NGN"})
	if err != nil {
		t.Fatalf("EnsureDestination: %v", err)
	}
	if dest.ProviderDestinationID != "pd_1" || dest.AccountName != "ADENIJI ADEWALE" || !dest.Usable {
		t.Fatalf("destination wrong: %+v", dest)
	}
	body := rs.bodyOf(t, "POST /v1/payouts/destinations")
	if body["bank_code"] != "058" || body["account_number"] != "0424170849" || body["type"] != "bank_account" {
		t.Fatalf("destination body wrong: %v", body)
	}
}

func TestBachs_EnsureDestination_PendingReviewIsNotUsable(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"POST /v1/payouts/destinations": {body: map[string]any{"id": "pd_2", "account_name": "X", "status": "pending_review", "is_usable": false}},
	})
	b := newTestBachs(t, rs.srv.URL)
	dest, _ := b.EnsureDestination(context.Background(), DestinationQuery{BankCode: "058", AccountNumber: "0000000000"})
	if dest.Usable {
		t.Fatal("pending_review + is_usable:false must be Usable=false")
	}
}

func TestBachs_Transfer_PaysToDestination(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"POST /v1/payouts": {body: map[string]any{"id": "po_1", "status": "processing"}},
	})
	b := newTestBachs(t, rs.srv.URL)
	res, err := b.Transfer(context.Background(), TransferReq{
		Reference: "payout-1", Amount: money.New(100000, money.NGN), ProviderDestinationID: "pd_1", Narration: "Servd payout",
	})
	if err != nil {
		t.Fatalf("Transfer: %v", err)
	}
	if res.ProviderRef != "po_1" || res.Status != "processing" {
		t.Fatalf("transfer result wrong: %+v", res)
	}
	body := rs.bodyOf(t, "POST /v1/payouts")
	if body["destination"] != "pd_1" || body["amount"] != "1000.00" || body["reference"] != "payout-1" {
		t.Fatalf("transfer body wrong: %v", body)
	}
}

func TestBachs_Transfer_RequiresDestination(t *testing.T) {
	b := newTestBachs(t, "http://unused")
	if _, err := b.Transfer(context.Background(), TransferReq{Reference: "x", Amount: money.New(1, money.NGN)}); err == nil {
		t.Fatal("must reject a transfer with no destination id")
	}
}

func TestBachs_VerifyTransfer_MapsStatuses(t *testing.T) {
	cases := []struct{ in, want string }{
		{"completed", "completed"}, {"paid", "completed"}, {"failed", "failed"},
		{"reversed", "failed"}, {"processing", "processing"}, {"queued", "processing"},
	}
	for _, tc := range cases {
		rs := newRouteStub(t, map[string]routeResp{
			"GET /v1/payouts": {body: map[string]any{"id": "po_1", "status": tc.in}},
		})
		b := newTestBachs(t, rs.srv.URL)
		res, err := b.VerifyTransfer(context.Background(), "po_1")
		if err != nil {
			t.Fatalf("VerifyTransfer(%s): %v", tc.in, err)
		}
		if res.Status != tc.want {
			t.Fatalf("status %q mapped to %q, want %q", tc.in, res.Status, tc.want)
		}
	}
}

// ---- VerifyCharge now surfaces ChargeID from charge.payment_id ----

func TestBachs_VerifyCharge_SurfacesChargeIdFromChargePaymentId(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"GET /v1/checkout-sessions": {body: map[string]any{
			"checkout_id": "chk_1", "status": "completed", "amount": "5000.00", "currency": "NGN",
			"charge": map[string]any{"payment_id": "ch_55", "status": "succeeded"},
		}},
	})
	b := newTestBachs(t, rs.srv.URL)
	res, err := b.VerifyCharge(context.Background(), "chk_1")
	if err != nil {
		t.Fatalf("VerifyCharge: %v", err)
	}
	if res.Status != "successful" {
		t.Fatalf("status = %q", res.Status)
	}
	if res.ProviderRef != "chk_1" {
		t.Fatalf("ProviderRef must stay the checkout_id, got %q", res.ProviderRef)
	}
	if res.ChargeID != "ch_55" {
		t.Fatalf("ChargeID must come from charge.payment_id, got %q", res.ChargeID)
	}
}

// ---- VerifyCharge routes a direct charge (ch_) to /v1/payments, a checkout (chk_) to checkouts ----

func TestBachs_VerifyCharge_DirectChargeUsesPaymentsEndpoint(t *testing.T) {
	// A "ch_..." id is a direct charge (renewal) — it must be polled at GET /v1/payments/{id}, NOT the
	// checkout endpoint (sprint 016 live finding: an off-session renewal has no checkout, so retrieving
	// it as a checkout always fails and falsely dunns the renewal).
	rs := newRouteStub(t, map[string]routeResp{
		"GET /v1/payments": {body: map[string]any{"payment_id": "ch_42", "status": "succeeded", "amount": "10000.00", "currency": "NGN"}},
	})
	b := newTestBachs(t, rs.srv.URL)
	res, err := b.VerifyCharge(context.Background(), "ch_42")
	if err != nil {
		t.Fatalf("VerifyCharge(ch_): %v", err)
	}
	if res.Status != "successful" || res.ProviderRef != "ch_42" || res.ChargeID != "ch_42" {
		t.Fatalf("direct-charge verify wrong: %+v", res)
	}
	if _, hitCheckout := rs.seen["GET /v1/checkout-sessions/ch_42"]; hitCheckout {
		t.Fatal("a ch_ id must NOT hit the checkout endpoint")
	}
	if _, hitPayments := rs.seen["GET /v1/payments/ch_42"]; !hitPayments {
		t.Fatal("a ch_ id must hit GET /v1/payments/{id}")
	}
}

func TestBachs_VerifyCharge_CheckoutStillUsesCheckoutEndpoint(t *testing.T) {
	rs := newRouteStub(t, map[string]routeResp{
		"GET /v1/checkout-sessions": {body: map[string]any{"checkout_id": "chk_1", "status": "completed", "charge": map[string]any{"payment_id": "ch_9"}}},
	})
	b := newTestBachs(t, rs.srv.URL)
	res, err := b.VerifyCharge(context.Background(), "chk_1")
	if err != nil {
		t.Fatalf("VerifyCharge(chk_): %v", err)
	}
	if res.ProviderRef != "chk_1" || res.ChargeID != "ch_9" {
		t.Fatalf("checkout verify wrong: %+v", res)
	}
	if _, ok := rs.seen["GET /v1/checkout-sessions/chk_1"]; !ok {
		t.Fatal("a chk_ id must hit the checkout endpoint")
	}
}

// ---- VerifyWebhook: id split + card-setup event shape ----

func TestBachs_VerifyWebhook_SplitsCheckoutAndChargeIds(t *testing.T) {
	b := newTestBachs(t, "http://unused")
	raw := []byte(`{"type":"checkout.completed","data":{"checkout_id":"chk_9","charge":{"payment_id":"ch_9"},"reference":"ord-1","amount":"100.00","currency":"NGN"}}`)
	ev := signedBachsEvent(t, b, raw)
	if !ev.Verified {
		t.Fatal("must verify")
	}
	if ev.ProviderID != "chk_9" {
		t.Fatalf("ProviderID must be checkout_id, got %q", ev.ProviderID)
	}
	if ev.ChargeID != "ch_9" {
		t.Fatalf("ChargeID must be charge.payment_id, got %q", ev.ChargeID)
	}
}

func TestBachs_VerifyWebhook_CardSetupComplete(t *testing.T) {
	b := newTestBachs(t, "http://unused")
	raw := []byte(`{"type":"payment_method.saved","data":{"payment_method_id":"pm_1","customer":{"customer_id":"cust_1"},"metadata":{"subscriptionId":"sub-77"}}}`)
	ev := signedBachsEvent(t, b, raw)
	if ev.Kind != WebhookKindCardSetupComplete {
		t.Fatalf("kind = %q, want %q", ev.Kind, WebhookKindCardSetupComplete)
	}
	if ev.ProviderID != "pm_1" {
		t.Fatalf("card-setup ProviderID must be the pm_ id, got %q", ev.ProviderID)
	}
	if ev.Reference != "sub-77" {
		t.Fatalf("card-setup Reference must be the subscription id from metadata, got %q", ev.Reference)
	}
	if ev.ChargeID != "cust_1" {
		t.Fatalf("card-setup ChargeID must carry the cust_ id, got %q", ev.ChargeID)
	}
}

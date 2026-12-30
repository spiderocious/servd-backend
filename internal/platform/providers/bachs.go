package providers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"servd/backend/internal/platform/money"
)

// bachs is the real Bachs PaymentProvider — a third provider alongside Payshiga/Paystack. Bachs is a
// HOSTED-CHECKOUT + PRODUCT-CATALOG gateway: you create products in its dashboard and a checkout
// takes a product_cart of {product_id, quantity}, not an arbitrary amount. Servd orders are arbitrary
// computed totals, so we map ONE dashboard product (BachsProductID) to EVERY order and pass the order
// total as a per-item fixed-price OVERRIDE in the cart — Servd stays the price authority (prices are
// always chosen server-side; Bachs's catalog price is never trusted). Nothing Bachs-specific leaks
// past this file: its decimal-string amounts, cart shape, checkout_id and event names all map to our
// money.Money / ChargeReq / ChargeResult / WebhookEvent here.
//
// Poll-first (the house rule): CreateCharge opens a hosted checkout; VerifyCharge GETs the checkout
// and is the PRIMARY settle signal; VerifyWebhook validates X-Bachs-Signature-V2 as a secondary
// nudge that triggers the same reconcile. A charge settles from polling even if no webhook arrives.
//
// Wire facts this client is built to (docs.bachs.io, read 2026-12-18):
//   - Auth: Authorization: Bearer <apiKey>. The key prefix picks the environment (sk_sandbox_ →
//     sandbox-api.bachs.io, sk_live_ → api.bachs.io); do NOT also pass an environment.
//   - Amounts are DECIMAL STRINGS at the currency's precision ("75000.00"), never minor units. We
//     convert int64-minor ↔ decimal-string with integer math only (no floats — house rule).
//   - Create checkout: POST /v1/checkout-sessions {product_cart:[{product_id,quantity,pricing}],
//     reference, success_url, metadata}. Response: checkout_id, checkout_url, status ("open").
//   - Retrieve: GET /v1/checkout-sessions/{checkout_id}; fulfil only when status == "completed".
//   - Webhook V2 signature: header X-Bachs-Signature-V2 = "t=<ts>,v1=<sig>[,v1=<sig>...]"; sig is
//     hex HMAC-SHA256 of "<ts>.<rawbody>" keyed with the endpoint's whsec_ secret; 300s tolerance;
//     accept if ANY v1= candidate matches (so secret rotation keeps verifying). Legacy header
//     X-Bachs-Signature + X-Bachs-Timestamp carry the same digest and are accepted as a fallback.
//   - Events for one-time checkout: checkout.completed and collection.succeeded (fulfil on whichever
//     arrives first, after re-verifying the checkout is completed + amount/currency match).
//
// VERIFY-against-sandbox (confirm before trusting for real money — same discipline as the others):
//   - the per-item pricing override shape for a dynamic amount: we send pricing:{price_type:"fixed",
//     amount:"<decimal>"} on the cart item. CONFIRM Bachs honours a per-checkout override over the
//     catalog price (the checkout-sessions guide documents it; confirm the exact field names).
//   - the retrieved checkout object's status enum + where amount/currency live (the guide only shows
//     status:"open" on create; the object schema page carries the full enum). We treat "completed" as
//     settled and anything else as pending.
//   - recurring/subscriptions: Bachs creates a subscription via a RECURRING-PRODUCT checkout (no
//     charge-authorization endpoint), so ChargeAuthorization/CreateCardSetup have no faithful Bachs
//     mapping. We fail those closed (see below) rather than invent an endpoint; Servd's own
//     subscription engine should use Payshiga/Paystack for card-on-file recurring charges, and a
//     Bachs-native recurring checkout is a separate, documented design (DESIGN-bachs-payments.md).
type bachs struct {
	http          *payHTTP
	apiKey        string
	webhookSecret string
	productID     string
	successURL    string
	log           *slog.Logger
}

// BachsConfig configures the client. APIKey + ProductID are both required; either empty → not
// registered (mock/others stay active). BaseURL defaults from the key prefix. WebhookSecret is the
// dashboard whsec_ secret (NOT the API key). SuccessURL is the public "payment done" redirect.
type BachsConfig struct {
	APIKey        string
	ProductID     string
	WebhookSecret string
	BaseURL       string
	SuccessURL    string
}

// NewBachs builds the client, or returns (nil,false) when the key or product id is missing.
func NewBachs(cfg BachsConfig, log *slog.Logger) (*bachs, bool) {
	key := strings.TrimSpace(cfg.APIKey)
	pid := strings.TrimSpace(cfg.ProductID)
	if key == "" || pid == "" {
		return nil, false
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = bachsBaseForKey(key)
	}
	h := newPayHTTP("bachs", base, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+key) }, log)
	return &bachs{
		http:          h,
		apiKey:        key,
		webhookSecret: strings.TrimSpace(cfg.WebhookSecret),
		productID:     pid,
		successURL:    strings.TrimSpace(cfg.SuccessURL),
		log:           log,
	}, true
}

// bachsBaseForKey picks the host from the key prefix: a live key → production, anything else → the
// sandbox (the safe default when the prefix is unexpected — we never point an unknown key at prod).
func bachsBaseForKey(key string) string {
	if strings.HasPrefix(key, "sk_live_") {
		return "https://api.bachs.io"
	}
	return "https://sandbox-api.bachs.io"
}

func (b *bachs) Name() string { return "bachs" }

// --- charges (hosted checkout) ---

// bachsCartItem is one cart line. pricing overrides the catalog price for this checkout only.
type bachsCartItem struct {
	ProductID string        `json:"product_id"`
	Quantity  int           `json:"quantity"`
	Pricing   *bachsPricing `json:"pricing,omitempty"`
}
type bachsPricing struct {
	PriceType string `json:"price_type"` // "fixed"
	Amount    string `json:"amount"`     // decimal string at currency precision
}

type bachsCheckoutResp struct {
	CheckoutID  string `json:"checkout_id"`
	CheckoutURL string `json:"checkout_url"`
	Status      string `json:"status"`    // open | completed | expired | ...
	Amount      string `json:"amount"`    // decimal string (present on retrieve)
	Currency    string `json:"currency"`  // ISO code (present on retrieve)
	Reference   string `json:"reference"` // our order reference
	// #18 method detail on a completed checkout. [VERIFY exact field names vs a real retrieve payload;
	// unknown shape ⇒ Auth stays nil (no fabrication).]
	PaymentMethod struct {
		Brand string `json:"brand"`
		Last4 string `json:"last4"`
		Bank  string `json:"bank_name"`
		USSD  string `json:"ussd_code"`
	} `json:"payment_method"`
}

func (b *bachs) CreateCharge(ctx context.Context, req ChargeReq) (ChargeResult, error) {
	amt, err := minorToDecimalString(req.Amount)
	if err != nil {
		return ChargeResult{}, fmt.Errorf("bachs: amount: %w", err)
	}
	body := map[string]any{
		"product_cart": []bachsCartItem{{
			ProductID: b.productID,
			Quantity:  1,
			Pricing:   &bachsPricing{PriceType: "fixed", Amount: amt}, // VERIFY override shape
		}},
		"reference": req.Reference, // our order ref — unique per org, forever (even after expiry)
		"metadata":  req.Metadata,
	}
	if req.Email != "" {
		body["customer"] = map[string]any{"email": req.Email}
	}
	if b.successURL != "" {
		body["success_url"] = b.successURL // must be a public URL even in sandbox
	}
	var out bachsCheckoutResp
	if err := b.http.do(ctx, "POST", "/v1/checkout-sessions", body, &out); err != nil {
		return ChargeResult{}, err
	}
	return ChargeResult{
		ProviderRef: out.CheckoutID, // we poll + reconcile on the checkout_id
		Status:      mapBachsCheckoutStatus(out.Status),
		HostedURL:   out.CheckoutURL,
	}, nil
}

// VerifyCharge GETs the checkout by id — the poll-first PRIMARY settle check. ref is the checkout_id
// we stored as provider_ref at CreateCharge. Fulfilment only ever follows a "completed" here.
func (b *bachs) VerifyCharge(ctx context.Context, ref string) (ChargeResult, error) {
	var out bachsCheckoutResp
	if err := b.http.do(ctx, "GET", "/v1/checkout-sessions/"+ref, nil, &out); err != nil {
		return ChargeResult{}, err
	}
	res := ChargeResult{
		ProviderRef: refOr(out.CheckoutID, ref),
		Status:      mapBachsCheckoutStatus(out.Status),
	}
	// Surface the verified amount so the reconcile guard can match it against the stored order total
	// before fulfilling (docs: "match amount+currency before fulfilling"). Only on a settled checkout
	// with a parseable amount — otherwise leave it zero so the guard is skipped.
	if res.Status == "successful" && out.Amount != "" {
		cur := money.Currency(out.Currency)
		if cur == "" {
			cur = money.NGN
		}
		if m, err := decimalStringToMinor(out.Amount, cur); err == nil {
			res.Amount = m
		}
	}
	if d := (PaymentAuthDetail{CardBrand: strings.ToLower(out.PaymentMethod.Brand), CardLast4: out.PaymentMethod.Last4, BankName: out.PaymentMethod.Bank, UssdCode: out.PaymentMethod.USSD}); d != (PaymentAuthDetail{}) {
		res.Auth = &d // #18
	}
	return res, nil
}

func mapBachsCheckoutStatus(s string) string {
	switch strings.ToLower(s) {
	case "completed":
		return "successful"
	case "expired", "cancelled", "canceled", "failed":
		return "failed"
	default:
		return "pending" // open / processing / anything else → keep polling
	}
}

// ChargeAuthorization has no faithful Bachs mapping: Bachs creates a subscription via a recurring-
// product checkout, not a charge against a stored authorization. Fail closed rather than invent an
// endpoint — Servd's subscription engine uses Payshiga/Paystack for card-on-file recurring charges.
func (b *bachs) ChargeAuthorization(ctx context.Context, req AuthChargeReq) (ChargeResult, error) {
	return ChargeResult{}, fmt.Errorf("bachs: ChargeAuthorization unsupported (recurring is a recurring-product checkout, not a stored-auth charge)")
}

// CreateCardSetup likewise has no faithful mapping (no add-card-without-charge primitive; a reusable
// card is established by the recurring checkout's customer). Fail closed.
func (b *bachs) CreateCardSetup(ctx context.Context, req CardSetupReq) (CardSetupResult, error) {
	return CardSetupResult{}, fmt.Errorf("bachs: CreateCardSetup unsupported (card reuse is via a recurring-product checkout's customer)")
}

// --- refunds ---

// Refund issues a refund against the charge. The SDK does not cover refunds (so the documented API is
// the path); we send the amount as a decimal string when partial, omit it for a full refund. [VERIFY
// the exact refund endpoint + request shape against the API reference.]
func (b *bachs) Refund(ctx context.Context, req RefundReq) (RefundResult, error) {
	body := map[string]any{"charge_id": req.ProviderRef}
	if req.Amount.Amount() > 0 {
		amt, err := minorToDecimalString(req.Amount)
		if err != nil {
			return RefundResult{}, fmt.Errorf("bachs: refund amount: %w", err)
		}
		body["amount"] = amt
	}
	var out struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := b.http.do(ctx, "POST", "/v1/refunds", body, &out); err != nil { // VERIFY path
		return RefundResult{}, err
	}
	st := "successful"
	if out.Status != "" && !strings.EqualFold(out.Status, "succeeded") && !strings.EqualFold(out.Status, "completed") {
		st = strings.ToLower(out.Status)
	}
	return RefundResult{ProviderRef: refOr(out.ID, req.ProviderRef), Status: st}, nil
}

// --- payouts / transfers ---
// Bachs payouts are a Connect/marketplace concern outside this integration's scope. Fail closed so a
// misconfiguration can never silently route a Servd payout through Bachs.

func (b *bachs) ListBanks(ctx context.Context, currency string) ([]Bank, error) {
	return nil, fmt.Errorf("bachs: ListBanks unsupported")
}

func (b *bachs) ResolveAccount(ctx context.Context, q AccountQuery) (AccountName, error) {
	return AccountName{Resolved: false}, fmt.Errorf("bachs: ResolveAccount unsupported")
}
func (b *bachs) Transfer(ctx context.Context, req TransferReq) (TransferResult, error) {
	return TransferResult{}, fmt.Errorf("bachs: Transfer unsupported")
}
func (b *bachs) VerifyTransfer(ctx context.Context, providerRef string) (TransferResult, error) {
	return TransferResult{}, fmt.Errorf("bachs: VerifyTransfer unsupported")
}

// --- webhook ---

// VerifyWebhook validates X-Bachs-Signature-V2 over the RAW body before any JSON is trusted. The V2
// header is "t=<ts>,v1=<sig>[,v1=<sig>...]"; each v1 is hex HMAC-SHA256 of "<ts>.<rawbody>" keyed
// with the whsec_ secret. We accept if ANY v1 matches (rotation sends two), enforce a 300s timestamp
// tolerance (stops replay), and fall back to the legacy X-Bachs-Signature + X-Bachs-Timestamp pair
// which carry the same digest. An unverifiable event is NEVER treated as verified (fail closed).
func (b *bachs) VerifyWebhook(ctx context.Context, raw []byte, headers map[string]string) (WebhookEvent, error) {
	ts, sigs := parseBachsV2(headerLookup(headers, "X-Bachs-Signature-V2"))
	if ts == "" {
		// Legacy pair carries the same "<ts>.<body>" HMAC-SHA256 digest.
		ts = headerLookup(headers, "X-Bachs-Timestamp")
		if s := headerLookup(headers, "X-Bachs-Signature"); s != "" {
			sigs = append(sigs, s)
		}
	}
	if !verifyBachsSignature(b.webhookSecret, ts, raw, sigs, time.Now()) {
		return WebhookEvent{Verified: false}, nil
	}
	var body struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			CheckoutID string `json:"checkout_id"`
			ChargeID   string `json:"charge_id"`
			Reference  string `json:"reference"`
			Status     string `json:"status"`
			Amount     string `json:"amount"`
			Currency   string `json:"currency"`
			// #18 method detail. [VERIFY: Bachs's exact field names for masked card / bank on a
			// completed checkout — the common shape; confirm against a real payload. Unknown shape ⇒
			// Auth stays nil, no fabrication.]
			PaymentMethod struct {
				Brand string `json:"brand"`
				Last4 string `json:"last4"`
				Bank  string `json:"bank_name"`
				USSD  string `json:"ussd_code"`
			} `json:"payment_method"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return WebhookEvent{Verified: false}, err
	}
	cur := money.Currency(body.Data.Currency)
	if cur == "" {
		cur = money.NGN
	}
	amt := money.Zero(cur)
	if body.Data.Amount != "" {
		if m, err := decimalStringToMinor(body.Data.Amount, cur); err == nil {
			amt = m
		}
	}
	ev := WebhookEvent{
		Kind:       mapBachsEvent(body.Type),
		Reference:  refOr(body.Data.Reference, body.Data.CheckoutID),
		ProviderID: refOr(body.Data.CheckoutID, body.Data.ChargeID),
		Amount:     amt,
		Verified:   true,
	}
	if d := (PaymentAuthDetail{CardBrand: strings.ToLower(body.Data.PaymentMethod.Brand), CardLast4: body.Data.PaymentMethod.Last4, BankName: body.Data.PaymentMethod.Bank, UssdCode: body.Data.PaymentMethod.USSD}); d != (PaymentAuthDetail{}) {
		ev.Auth = &d
	}
	return ev, nil
}

// mapBachsEvent maps Bachs event types onto our generic kinds. checkout.completed / collection.succeeded
// both mean "this checkout was paid" — our handler re-verifies the checkout before fulfilling, so both
// map to charge.success. collection.failed is NOT final at Bachs (a later payment can still complete the
// checkout), so it maps to a non-terminal kind the reconciler simply keeps polling on.
func mapBachsEvent(t string) string {
	switch strings.ToLower(t) {
	case "checkout.completed", "collection.succeeded":
		return "charge.success"
	case "checkout.expired":
		return "charge.failed"
	default:
		return t // collection.failed / collection.underpaid / others: non-terminal, poll on
	}
}

// parseBachsV2 splits "t=<ts>,v1=<sig>,v1=<sig>" into the timestamp and every v1 candidate.
func parseBachsV2(header string) (ts string, sigs []string) {
	if header == "" {
		return "", nil
	}
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(part, "t="):
			ts = strings.TrimPrefix(part, "t=")
		case strings.HasPrefix(part, "v1="):
			sigs = append(sigs, strings.TrimPrefix(part, "v1="))
		}
	}
	return ts, sigs
}

// verifyBachsSignature recomputes HMAC-SHA256 of "<ts>.<rawbody>" and constant-time-compares it to
// each candidate. It fails closed on a missing secret/timestamp/signature, a non-numeric timestamp,
// or a timestamp outside ±300s of now (replay guard). now is injected so tests are deterministic.
func verifyBachsSignature(secret, ts string, raw []byte, sigs []string, now time.Time) bool {
	if secret == "" || ts == "" || len(sigs) == 0 {
		return false
	}
	tsec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	const toleranceSec = 300
	delta := now.Unix() - tsec
	if delta < 0 {
		delta = -delta
	}
	if delta > toleranceSec {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts))
	mac.Write([]byte("."))
	mac.Write(raw)
	expected := mac.Sum(nil)
	for _, s := range sigs {
		got, err := hex.DecodeString(strings.TrimSpace(s))
		if err != nil {
			continue
		}
		if hmac.Equal(expected, got) {
			return true
		}
	}
	return false
}

// --- amount conversion (decimal string ↔ int64 minor, NO FLOATS) -----------------------------------
// Bachs amounts are decimal strings at the currency's precision; Servd money is int64 minor units.
// These convert both ways with pure integer math so "no floats, ever" holds end to end.

// minorToDecimalString renders int64 minor units as a fixed-precision decimal string, e.g.
// New(7500000, NGN) → "75000.00". Negative amounts are rejected (a charge/refund is never negative).
func minorToDecimalString(m money.Money) (string, error) {
	n := m.Amount()
	if n < 0 {
		return "", fmt.Errorf("negative amount %d", n)
	}
	dec := m.Currency().Decimals()
	if dec == 0 {
		return strconv.FormatInt(n, 10), nil
	}
	scale := int64(1)
	for i := 0; i < dec; i++ {
		scale *= 10
	}
	major := n / scale
	minor := n % scale
	return fmt.Sprintf("%d.%0*d", major, dec, minor), nil
}

// decimalStringToMinor parses a decimal string into int64 minor units for the given currency, with
// integer math only (no ParseFloat). It accepts an optional sign, a missing/short/long fractional
// part (padded or, if longer than the currency precision, rejected rather than silently rounded), and
// rejects anything non-numeric. "75000" and "75000.0" and "75000.00" all yield 7_500_000 for NGN.
func decimalStringToMinor(s string, cur money.Currency) (money.Money, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return money.Zero(cur), fmt.Errorf("empty amount")
	}
	neg := false
	if strings.HasPrefix(s, "-") {
		neg, s = true, s[1:]
	} else if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	dec := cur.Decimals()
	intPart, fracPart := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, fracPart = s[:i], s[i+1:]
	}
	if intPart == "" {
		intPart = "0"
	}
	if len(fracPart) > dec {
		return money.Zero(cur), fmt.Errorf("amount %q has more precision than %s allows", s, cur)
	}
	for len(fracPart) < dec {
		fracPart += "0"
	}
	whole := intPart + fracPart
	n, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return money.Zero(cur), fmt.Errorf("bad amount %q: %w", s, err)
	}
	if neg {
		n = -n
	}
	return money.New(n, cur), nil
}

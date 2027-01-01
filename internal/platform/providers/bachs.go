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
	// charge carries the real charge/payment id on a retrieved checkout. VERIFIED LIVE: the refund key
	// ("ch_...") lives at charge.payment_id, NOT a top-level charge_id (research/sandbox-verified/
	// checkout-customer-charge.md). We read it into ChargeResult.ChargeID so the refund path uses the
	// right identifier.
	Charge struct {
		PaymentID string `json:"payment_id"`
		Status    string `json:"status"`
	} `json:"charge"`
	// customer echoes the cust_... id on a retrieved checkout (used when establishing a reusable card).
	Customer struct {
		ID string `json:"id"`
	} `json:"customer"`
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
	// A direct charge (renewal via POST /v1/charges) is keyed by a "ch_..." PAYMENT id and has NO
	// checkout — it must be polled at GET /v1/payments/{id}, NOT the checkout endpoint (sprint 016,
	// found live: an off-session renewal charge comes back "open" then settles at /payments, so
	// retrieving it as a checkout always fails and falsely dunns the renewal). A "chk_..." or anything
	// else is a hosted checkout and uses the checkout retrieve below.
	if strings.HasPrefix(ref, "ch_") {
		return b.verifyPayment(ctx, ref)
	}
	var out bachsCheckoutResp
	if err := b.http.do(ctx, "GET", "/v1/checkout-sessions/"+ref, nil, &out); err != nil {
		return ChargeResult{}, err
	}
	res := ChargeResult{
		ProviderRef: refOr(out.CheckoutID, ref),
		Status:      mapBachsCheckoutStatus(out.Status),
		ChargeID:    out.Charge.PaymentID, // the "ch_..." refund key (sprint 016); empty if not yet present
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

// verifyPayment retrieves a direct charge by its "ch_..." payment id (GET /v1/payments/{id}) — the
// poll-verify path for an off-session renewal charge (sprint 016, verified live: status goes
// "open"→"succeeded" here within seconds). ProviderRef + ChargeID both stay the ch_ id (for a direct
// charge the payment id IS the refund key).
func (b *bachs) verifyPayment(ctx context.Context, id string) (ChargeResult, error) {
	var out struct {
		PaymentID string `json:"payment_id"`
		Status    string `json:"status"`
		Amount    string `json:"amount"`
		Currency  string `json:"currency"`
	}
	if err := b.http.do(ctx, "GET", "/v1/payments/"+id, nil, &out); err != nil {
		return ChargeResult{}, err
	}
	res := ChargeResult{
		ProviderRef: refOr(out.PaymentID, id),
		Status:      mapBachsChargeStatus(out.Status),
		ChargeID:    refOr(out.PaymentID, id),
	}
	if res.Status == "successful" && out.Amount != "" {
		cur := money.Currency(out.Currency)
		if cur == "" {
			cur = money.NGN
		}
		if m, err := decimalStringToMinor(out.Amount, cur); err == nil {
			res.Amount = m
		}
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

// ChargeAuthorization charges a saved card off-session (sprint 016) — the primitive Servd's own
// subscription engine recurs on. VERIFIED LIVE (full-e2e-run.md A4): POST /v1/charges with the
// customer + payment_method ids settles an arbitrary NGN amount. Poll-first — the charge may come back
// "open"/"processing" and settle shortly, so the caller re-verifies via GET /v1/payments/{ch_...}. Both
// CustomerRef (cust_...) and AuthRef (the pm_... payment method) are required here; a Bachs recurring
// charge keys on the (customer, payment_method) pair, not a single token.
func (b *bachs) ChargeAuthorization(ctx context.Context, req AuthChargeReq) (ChargeResult, error) {
	if strings.TrimSpace(req.CustomerRef) == "" || strings.TrimSpace(req.AuthRef) == "" {
		return ChargeResult{}, fmt.Errorf("bachs: ChargeAuthorization needs both customer and payment_method ids")
	}
	amt, err := minorToDecimalString(req.Amount)
	if err != nil {
		return ChargeResult{}, fmt.Errorf("bachs: charge amount: %w", err)
	}
	body := map[string]any{
		"customer":       req.CustomerRef,
		"payment_method": req.AuthRef,
		"amount":         amt,
		"currency":       string(req.Amount.Currency()),
		"reference":      req.Reference,
	}
	var out struct {
		PaymentID string `json:"payment_id"` // the "ch_..." id
		Status    string `json:"status"`     // open | processing | succeeded | failed
		Amount    string `json:"amount"`
		Currency  string `json:"currency"`
	}
	if err := b.http.do(ctx, "POST", "/v1/charges", body, &out); err != nil {
		return ChargeResult{}, err
	}
	res := ChargeResult{
		ProviderRef: out.PaymentID,
		Status:      mapBachsChargeStatus(out.Status),
		ChargeID:    out.PaymentID, // direct charge: the payment id IS the refund key
	}
	if res.Status == "successful" && out.Amount != "" {
		cur := money.Currency(out.Currency)
		if cur == "" {
			cur = req.Amount.Currency()
		}
		if m, perr := decimalStringToMinor(out.Amount, cur); perr == nil {
			res.Amount = m
		}
	}
	return res, nil
}

// CreateCardSetup establishes a reusable card by charging req.ChargeNow through a save-while-pay hosted
// checkout (sprint 016). Bachs has no zero-amount NGN card-save, so the module always charges a real
// ChargeNow here (decision §2). Two steps, both VERIFIED LIVE (full-e2e-run.md A3, checkout-customer-
// charge.md): (1) POST /v1/customers mints the cust_... SYNCHRONOUSLY — we have CustomerRef before the
// checkout exists; (2) POST /v1/checkout-sessions with that customer + save_payment_method:true +
// pricing=ChargeNow returns the hosted URL. The pm_... (AuthRef) is NOT synchronous — it arrives via the
// payment_method.saved webhook once the owner completes the hosted checkout, so AuthRef is empty here and
// ChargeStatus is "pending" until that webhook (or a later retrieve) confirms the charge landed.
func (b *bachs) CreateCardSetup(ctx context.Context, req CardSetupReq) (CardSetupResult, error) {
	if req.ChargeNow.Amount() <= 0 {
		return CardSetupResult{}, fmt.Errorf("bachs: CreateCardSetup needs a positive ChargeNow (no zero-amount NGN card save)")
	}
	// 1) mint the customer (synchronous).
	custBody := map[string]any{"email": req.Email}
	if n, ok := req.Metadata["name"]; ok && n != "" {
		custBody["name"] = n
	}
	var cust struct {
		CustomerID string `json:"customer_id"`
	}
	if err := b.http.do(ctx, "POST", "/v1/customers", custBody, &cust); err != nil {
		return CardSetupResult{}, fmt.Errorf("bachs: create customer: %w", err)
	}
	// 2) open a save-while-pay checkout charging ChargeNow.
	amt, err := minorToDecimalString(req.ChargeNow)
	if err != nil {
		return CardSetupResult{}, fmt.Errorf("bachs: card-setup amount: %w", err)
	}
	coBody := map[string]any{
		"pricing":             map[string]any{"currency": string(req.ChargeNow.Currency()), "amount": amt},
		"customer":            map[string]any{"customer_id": cust.CustomerID},
		"save_payment_method": true,
		"reference":           req.Reference,
		"metadata":            req.Metadata,
	}
	if b.successURL != "" {
		coBody["success_url"] = b.successURL
	}
	var out bachsCheckoutResp
	if err := b.http.do(ctx, "POST", "/v1/checkout-sessions", coBody, &out); err != nil {
		return CardSetupResult{}, fmt.Errorf("bachs: card-setup checkout: %w", err)
	}
	return CardSetupResult{
		HostedURL:    out.CheckoutURL,
		Reference:    refOr(out.CheckoutID, req.Reference),
		CustomerRef:  cust.CustomerID, // synchronous — stored now, no webhook wait
		AuthRef:      "",              // pm_... arrives via payment_method.saved webhook
		ChargeStatus: "pending",       // confirmed charged once the hosted checkout completes
	}, nil
}

// mapBachsChargeStatus maps POST /v1/charges + GET /v1/payments statuses onto our charge vocabulary.
func mapBachsChargeStatus(s string) string {
	switch strings.ToLower(s) {
	case "succeeded", "completed", "success":
		return "successful"
	case "failed", "cancelled", "canceled":
		return "failed"
	default:
		return "pending" // open | processing | requires_* → keep polling
	}
}

// --- refunds ---

// Refund issues a refund against the charge. The SDK does not cover refunds (so the documented API is
// the path); we send the amount as a decimal string when partial, omit it for a full refund. [VERIFY
// the exact refund endpoint + request shape against the API reference.]
// Refund issues a refund against a CHARGE (sprint 016). VERIFIED LIVE (full-e2e-run.md A2): the request
// is {charge_id, reference (REQUIRED), amount? (omit for full)} and the response is {refund_id, charge_id,
// status: "processing"|"succeeded"|"failed", ...}. Three things the caller must get right, all confirmed:
//   - charge_id must be the "ch_..." charge id (payments.charge_ref), NOT the "chk_..." checkout_id that
//     lives in provider_ref — the payment service passes the right one via RefundReq.ProviderRef now.
//   - reference is required and must be unique per attempt — the payment service mints a per-refund UUID.
//   - the response id field is refund_id (not id), and "processing" is a valid (non-terminal) success.
func (b *bachs) Refund(ctx context.Context, req RefundReq) (RefundResult, error) {
	if strings.TrimSpace(req.ProviderRef) == "" {
		return RefundResult{}, fmt.Errorf("bachs: refund needs a charge id")
	}
	if strings.TrimSpace(req.Reference) == "" {
		return RefundResult{}, fmt.Errorf("bachs: refund needs a unique reference")
	}
	body := map[string]any{"charge_id": req.ProviderRef, "reference": req.Reference}
	if req.Amount.Amount() > 0 {
		amt, err := minorToDecimalString(req.Amount)
		if err != nil {
			return RefundResult{}, fmt.Errorf("bachs: refund amount: %w", err)
		}
		body["amount"] = amt
	}
	var out struct {
		RefundID string `json:"refund_id"`
		ChargeID string `json:"charge_id"`
		Status   string `json:"status"`
	}
	if err := b.http.do(ctx, "POST", "/v1/refunds", body, &out); err != nil {
		return RefundResult{}, err
	}
	return RefundResult{ProviderRef: refOr(out.RefundID, req.ProviderRef), Status: mapBachsRefundStatus(out.Status)}, nil
}

// mapBachsRefundStatus: a refund is accepted asynchronously ("processing") then settles. We treat
// processing/succeeded as a non-failure (the money is on its way; the books already reversed), and only
// an explicit failed/cancelled as a failure so the caller re-reverses the journal.
func mapBachsRefundStatus(s string) string {
	switch strings.ToLower(s) {
	case "failed", "cancelled", "canceled", "declined":
		return "failed"
	case "", "processing", "pending", "succeeded", "success", "completed":
		return "successful"
	default:
		return "successful"
	}
}

// --- payouts / transfers (sprint 016) ---
// Plain Bachs Payouts — NOT Connect/marketplace (research/pages/connect-vs-plain-payouts.md). The model:
// register a payout DESTINATION once (POST /v1/payouts/destinations → "pd_..."), then transfer to it
// (POST /v1/payouts {destination, amount, reference}); re-check state via GET /v1/payouts/{id}. All
// VERIFIED LIVE (full-e2e-run.md A5, account-name-resolution.md): destinations come back
// status:"approved"/is_usable:true with the resolved account_name in the SAME response.

// ListBanks → GET /v1/reference/banks?country=NG. The codes are what destinations/transfers accept.
func (b *bachs) ListBanks(ctx context.Context, currency string) ([]Bank, error) {
	country := bachsCountryForCurrency(currency)
	// VERIFIED LIVE (sandbox, 2026-12-30): GET /v1/reference/banks?country=NG returns
	// {"country":"NG","banks":[{"name":..,"code":..}]} — field names are name/code (NOT bank_name/
	// bank_code), 254 NGN banks.
	var out struct {
		Banks []struct {
			Code string `json:"code"`
			Name string `json:"name"`
		} `json:"banks"`
	}
	if err := b.http.do(ctx, "GET", "/v1/reference/banks?country="+country, nil, &out); err != nil {
		return nil, err
	}
	banks := make([]Bank, 0, len(out.Banks))
	for _, x := range out.Banks {
		if x.Code != "" {
			banks = append(banks, Bank{Code: x.Code, Name: x.Name})
		}
	}
	return banks, nil
}

// ResolveAccount for Bachs is best-effort: Bachs has no resolve-WITHOUT-create name-enquiry (the real
// resolution happens inside EnsureDestination's create response). So this validates the NUBAN shape and
// reports Resolved=true for a well-formed 10-digit number, leaving the authoritative name-resolution to
// EnsureDestination. A real behaviour difference vs Payshiga/Paystack, by design (sprint 016 RFC §2d).
func (b *bachs) ResolveAccount(ctx context.Context, q AccountQuery) (AccountName, error) {
	acct := strings.TrimSpace(q.AccountNumber)
	if len(acct) != 10 {
		return AccountName{Resolved: false}, nil
	}
	return AccountName{Resolved: true}, nil // name is resolved at EnsureDestination time
}

// EnsureDestination registers a payout destination and reads back the resolved name in one call.
// VERIFIED LIVE: account_name + status:"approved" + is_usable:true arrive in the create response.
func (b *bachs) EnsureDestination(ctx context.Context, q DestinationQuery) (Destination, error) {
	body := map[string]any{
		"type":           "bank_account",
		"bank_code":      q.BankCode,
		"account_number": q.AccountNumber,
		"currency":       bachsCurrencyOrNGN(q.Currency),
	}
	var out bachsDestinationResp
	if err := b.http.do(ctx, "POST", "/v1/payouts/destinations", body, &out); err != nil {
		return Destination{}, err
	}
	return Destination{
		ProviderDestinationID: out.ID,
		AccountName:           out.AccountName,
		Usable:                out.IsUsable || strings.EqualFold(out.Status, "approved"),
	}, nil
}

// Transfer pays to a pre-registered destination (POST /v1/payouts). Bachs ignores raw bank fields when a
// destination id is given; we require one (a Bachs payout is always to a destination object).
func (b *bachs) Transfer(ctx context.Context, req TransferReq) (TransferResult, error) {
	if strings.TrimSpace(req.ProviderDestinationID) == "" {
		return TransferResult{}, fmt.Errorf("bachs: Transfer needs a registered destination id")
	}
	amt, err := minorToDecimalString(req.Amount)
	if err != nil {
		return TransferResult{}, fmt.Errorf("bachs: transfer amount: %w", err)
	}
	body := map[string]any{
		"destination": req.ProviderDestinationID,
		"amount":      amt,
		"currency":    string(req.Amount.Currency()),
		"reference":   bachsReference(req.Reference),
		"narration":   req.Narration,
	}
	var out bachsPayoutResp
	if err := b.http.do(ctx, "POST", "/v1/payouts", body, &out); err != nil {
		return TransferResult{}, err
	}
	return bachsPayoutResult(out), nil
}

// bachsReference makes a caller reference acceptable to Bachs, which allows only 1-128 characters of letters, digits,
// '.', '-' and '_' (found live: our payout key "po:<uuid>" was refused with VALIDATION_ERROR, so EVERY payout failed).
// The mapping is deterministic, so a retry of the same payout still carries the same Bachs reference.
func bachsReference(ref string) string {
	out := make([]byte, 0, len(ref))
	for i := 0; i < len(ref) && len(out) < 128; i++ {
		c := ref[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			out = append(out, c)
		} else {
			out = append(out, '-')
		}
	}
	return string(out)
}

// VerifyTransfer re-checks a payout's state (GET /v1/payouts/{id}) for verify-before-retry.
func (b *bachs) VerifyTransfer(ctx context.Context, providerRef string) (TransferResult, error) {
	var out bachsPayoutResp
	if err := b.http.do(ctx, "GET", "/v1/payouts/"+providerRef, nil, &out); err != nil {
		return TransferResult{}, err
	}
	return bachsPayoutResult(out), nil
}

// bachsDestinationResp is the POST /v1/payouts/destinations response (sprint 016, verified live).
type bachsDestinationResp struct {
	ID          string `json:"id"`           // "pd_..."
	AccountName string `json:"account_name"` // resolved holder name (null-as-empty if key lacks scope)
	Status      string `json:"status"`       // "approved" | "pending_review" | ...
	IsUsable    bool   `json:"is_usable"`
}

// bachsPayoutResp is the POST /v1/payouts + GET /v1/payouts/{id} response.
type bachsPayoutResp struct {
	ID         string `json:"id"`
	Status     string `json:"status"` // pending | processing | completed | failed
	ReceiptURL string `json:"receipt_url"`
	FailReason string `json:"failure_reason"`
}

func bachsPayoutResult(out bachsPayoutResp) TransferResult {
	return TransferResult{
		ProviderRef: out.ID,
		Status:      mapBachsPayoutStatus(out.Status),
		ReceiptURL:  out.ReceiptURL,
		FailReason:  out.FailReason,
	}
}

// mapBachsPayoutStatus maps Bachs payout statuses onto our transfer vocabulary.
func mapBachsPayoutStatus(s string) string {
	switch strings.ToLower(s) {
	case "completed", "success", "succeeded", "paid":
		return "completed"
	case "failed", "cancelled", "canceled", "reversed":
		return "failed"
	default:
		return "processing" // pending | processing | queued → keep polling
	}
}

// bachsCountryForCurrency maps a currency to the country param ListBanks needs (NGN→NG today).
func bachsCountryForCurrency(currency string) string {
	switch strings.ToUpper(strings.TrimSpace(currency)) {
	case "NGN", "":
		return "NG"
	default:
		return strings.ToUpper(strings.TrimSpace(currency))
	}
}

func bachsCurrencyOrNGN(c string) string {
	if strings.TrimSpace(c) == "" {
		return "NGN"
	}
	return c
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
			// Some events carry the charge id nested under charge.payment_id (the same shape the
			// retrieved checkout uses) rather than a top-level charge_id. Read both; refOr prefers the
			// top-level charge_id when present. [VERIFY which shape a real payment_method.saved /
			// collection.succeeded delivery uses — see RFC §3b; both are read so either works.]
			Charge struct {
				PaymentID string `json:"payment_id"`
			} `json:"charge"`
			Reference string `json:"reference"`
			Status    string `json:"status"`
			Amount    string `json:"amount"`
			Currency  string `json:"currency"`
			// card-setup completion (payment_method.saved): the reusable pm_... id and the cust_... it
			// belongs to. VERIFIED LIVE field names (checkout-customer-charge.md): data.payment_method_id
			// + data.customer.customer_id. metadata echoes what we sent at CreateCardSetup (incl. the
			// subscription id as subscriptionId) so the handler can correlate even without a top-level
			// reference on this event.
			PaymentMethodID string `json:"payment_method_id"`
			Customer        struct {
				CustomerID string `json:"customer_id"`
			} `json:"customer"`
			Metadata struct {
				SubscriptionID string `json:"subscriptionId"`
			} `json:"metadata"`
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
	kind := mapBachsEvent(body.Type)
	ev := WebhookEvent{
		Kind:      kind,
		Reference: refOr(body.Data.Reference, body.Data.CheckoutID),
		// ProviderID stays the checkout_id (what we settle/verify on, stored in provider_ref). The
		// charge id ("ch_...", the refund key) rides SEPARATELY on ChargeID now — sprint 016 split so the
		// two ids never get confused (the old refOr folded both into one field, the refund bug's root).
		ProviderID: body.Data.CheckoutID,
		ChargeID:   refOr(body.Data.ChargeID, body.Data.Charge.PaymentID),
		Amount:     amt,
		Verified:   true,
	}
	// A card-setup completion carries different payload (sprint 016): ProviderID becomes the reusable
	// pm_... (the subscription handler stores it as the card auth), Reference becomes the subscription id
	// we put in metadata at CreateCardSetup (the correlation), and ChargeID carries the cust_... so the
	// handler can confirm the customer it belongs to.
	if kind == WebhookKindCardSetupComplete {
		ev.ProviderID = body.Data.PaymentMethodID
		ev.Reference = refOr(body.Data.Metadata.SubscriptionID, body.Data.Reference)
		ev.ChargeID = body.Data.Customer.CustomerID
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
	case "payment_method.saved":
		return WebhookKindCardSetupComplete // a reusable card was established (sprint 016)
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

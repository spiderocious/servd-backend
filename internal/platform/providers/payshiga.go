package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"servd/backend/internal/platform/money"
)

// payshiga is the real Payshiga PaymentProvider (RFC §6a.i Payshiga-first, external-research §1).
// Thin typed client over api.payshiga.com: `api-key` header auth (NOT Bearer), kobo amounts. Payshiga
// has no direct-charge endpoint — collection is via a payment LINK (`/payments/create/link`), with
// `recurring:true` yielding a reusable card authorization (its tokenization replacement). No official
// SDK exists, so this hand-written client is the one place the Payshiga wire contract lives.
//
// VERIFY-against-sandbox (external-research flags these; confirm before trusting for real money):
//   - BaseURL + whether a version segment prefixes paths (docs never resolve {{baseurl}}).
//   - amount unit: docs say both "×100" and "kobo" — we send minor units (kobo); CONFIRM.
//   - whether a raw bank transfer into a virtual account notifies via charge.success (the pay-at-table
//     path) — the research found no explicit inbound-credit webhook. CONFIRM the inbound event.
//   - the exact charge-status/verify endpoint (we use GET /transactions/{reference}).
//   - the dashboard "webhook secret token" vs the api-key for signing (we sign with WebhookSecret,
//     falling back to the api-key). CONFIRM which the account uses.
type payshiga struct {
	http          *payHTTP
	apiKey        string
	webhookSecret string
	callbackURL   string
	log           *slog.Logger
}

// PayshigaConfig configures the client. APIKey required; empty → not registered (mock stays default).
// WebhookSecret defaults to APIKey. BaseURL defaults to the only concrete host the docs show.
type PayshigaConfig struct {
	APIKey        string
	WebhookSecret string
	BaseURL       string
	CallbackURL   string
}

func NewPayshiga(cfg PayshigaConfig, log *slog.Logger) (*payshiga, bool) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, false
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = "https://api.payshiga.com" // VERIFY base + version segment against sandbox
	}
	whsec := cfg.WebhookSecret
	if whsec == "" {
		whsec = cfg.APIKey
	}
	key := cfg.APIKey
	h := newPayHTTP("payshiga", base, func(r *http.Request) { r.Header.Set("api-key", key) }, log)
	return &payshiga{http: h, apiKey: cfg.APIKey, webhookSecret: whsec, callbackURL: cfg.CallbackURL, log: log}, true
}

func (p *payshiga) Name() string { return "payshiga" }

// --- charges (payment links) ---

func (p *payshiga) CreateCharge(ctx context.Context, req ChargeReq) (ChargeResult, error) {
	body := map[string]any{
		"amount":    req.Amount.Amount(), // kobo — VERIFY vs ×100
		"currency":  string(req.Amount.Currency()),
		"reference": req.Reference,
		"email":     req.Email,
	}
	if p.callbackURL != "" {
		body["callbackUrl"] = p.callbackURL
	}
	var out struct {
		Data struct {
			Link      string `json:"link"`
			PaymentID string `json:"id"`
			Reference string `json:"reference"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "POST", "/payments/create/link", body, &out); err != nil {
		return ChargeResult{}, err
	}
	return ChargeResult{
		ProviderRef: refOr(out.Data.Reference, out.Data.PaymentID),
		Status:      "pending",
		HostedURL:   out.Data.Link,
	}, nil
}

// VerifyCharge polls a transaction by reference — the poll-first settle check. [VERIFY exact path.]
func (p *payshiga) VerifyCharge(ctx context.Context, ref string) (ChargeResult, error) {
	var out struct {
		Data struct {
			Status    string `json:"status"`
			Reference string `json:"reference"`
			AuthRef   string `json:"cardAuthReference"` // VERIFY field name for the card-auth
			// #18 method detail. [VERIFY the exact field names against a real verify payload; unknown
			// shape ⇒ Auth stays nil (no fabrication).]
			Card struct {
				Last4 string `json:"last4"`
				Brand string `json:"brand"`
			} `json:"card"`
			Bank string `json:"bankName"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "GET", "/transactions/"+ref, nil, &out); err != nil {
		return ChargeResult{}, err
	}
	res := ChargeResult{
		ProviderRef: out.Data.Reference,
		Status:      mapPayshigaStatus(out.Data.Status),
		AuthRef:     out.Data.AuthRef,
	}
	if d := (PaymentAuthDetail{CardBrand: strings.ToLower(out.Data.Card.Brand), CardLast4: out.Data.Card.Last4, BankName: out.Data.Bank}); d != (PaymentAuthDetail{}) {
		res.Auth = &d // #18
	}
	return res, nil
}

func mapPayshigaStatus(s string) string {
	switch strings.ToUpper(s) {
	case "SUCCESS", "SUCCESSFUL", "COMPLETED", "PAID":
		return "successful"
	case "FAILED", "DECLINED", "CANCELLED", "EXPIRED":
		return "failed"
	default:
		return "pending"
	}
}

// ChargeAuthorization charges a stored card-auth (recurring). Payshiga's recurring charge endpoint
// is not clearly documented; a recurring payment link against the stored auth is the mechanism.
// [VERIFY the exact recurring-charge call against sandbox.]
func (p *payshiga) ChargeAuthorization(ctx context.Context, req AuthChargeReq) (ChargeResult, error) {
	body := map[string]any{
		"amount":            req.Amount.Amount(),
		"currency":          string(req.Amount.Currency()),
		"reference":         req.Reference,
		"cardAuthReference": req.AuthRef, // VERIFY field name
		"recurring":         true,
	}
	var out struct {
		Data struct {
			Status    string `json:"status"`
			Reference string `json:"reference"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "POST", "/payments/create/link", body, &out); err != nil {
		return ChargeResult{}, err
	}
	return ChargeResult{ProviderRef: out.Data.Reference, Status: mapPayshigaStatus(out.Data.Status)}, nil
}

// CreateCardSetup opens a recurring card-auth payment link; the reusable auth arrives via a
// card-setup webhook or a later verify of the reference. [VERIFY customer object requirement.]
func (p *payshiga) CreateCardSetup(ctx context.Context, req CardSetupReq) (CardSetupResult, error) {
	body := map[string]any{
		"amount":    5000, // ≥ ₦50 required for a card-auth link (external-research §1b). VERIFY.
		"currency":  "NGN",
		"reference": req.Reference,
		"email":     req.Email,
		"recurring": true,
	}
	if p.callbackURL != "" {
		body["callbackUrl"] = p.callbackURL
	}
	var out struct {
		Data struct {
			Link      string `json:"link"`
			Reference string `json:"reference"`
			AuthRef   string `json:"cardAuthReference"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "POST", "/payments/create/link", body, &out); err != nil {
		return CardSetupResult{}, err
	}
	return CardSetupResult{HostedURL: out.Data.Link, Reference: out.Data.Reference, AuthRef: out.Data.AuthRef}, nil
}

// --- refunds ---

func (p *payshiga) Refund(ctx context.Context, req RefundReq) (RefundResult, error) {
	body := map[string]any{"reference": req.ProviderRef}
	if req.Amount.Amount() > 0 {
		body["amount"] = req.Amount.Amount() // partial — VERIFY partial-refund support
	}
	var out struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
		Success bool `json:"success"`
	}
	if err := p.http.do(ctx, "POST", "/refund", body, &out); err != nil {
		return RefundResult{}, err
	}
	st := "successful"
	if out.Data.Status != "" {
		st = mapPayshigaStatus(out.Data.Status)
	}
	return RefundResult{ProviderRef: req.ProviderRef, Status: st}, nil
}

// --- payouts / transfers ---

func (p *payshiga) ResolveAccount(ctx context.Context, q AccountQuery) (AccountName, error) {
	body := map[string]any{"currency": "NGN", "accountNumber": q.AccountNumber, "bankCode": q.BankCode}
	var out struct {
		Data struct {
			AccountName string `json:"accountName"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "POST", "/ng-bank/name-enquiry", body, &out); err != nil {
		if isNotFoundAccountErr(err) {
			return AccountName{Resolved: false}, nil
		}
		return AccountName{Resolved: false}, err
	}
	return AccountName{AccountName: out.Data.AccountName, Resolved: out.Data.AccountName != ""}, nil
}

// EnsureDestination (sprint 016): Payshiga has no destination-object concept — it pays to raw bank
// details on every Transfer. So this is just the name-enquiry, returning an empty ProviderDestinationID
// (the add-account flow treats empty as "not applicable" and stores no destination id). Usable mirrors
// whether the name resolved.
func (p *payshiga) EnsureDestination(ctx context.Context, q DestinationQuery) (Destination, error) {
	name, err := p.ResolveAccount(ctx, AccountQuery{BankCode: q.BankCode, AccountNumber: q.AccountNumber})
	if err != nil {
		return Destination{}, err
	}
	return Destination{AccountName: name.AccountName, Usable: name.Resolved}, nil
}

// ListBanks reads Payshiga's cached bank list (GET /banks?currency=NGN → [{id, bankCode, bankName}]).
// The envelope isn't pinned down in the docs (bare array vs {data:[…]}), so both shapes are accepted.
func (p *payshiga) ListBanks(ctx context.Context, currency string) ([]Bank, error) {
	var raw json.RawMessage
	if err := p.http.do(ctx, "GET", "/banks?currency="+currency, nil, &raw); err != nil {
		return nil, err
	}
	type item struct {
		BankCode string `json:"bankCode"`
		BankName string `json:"bankName"`
	}
	var items []item
	if err := json.Unmarshal(raw, &items); err != nil {
		var wrapped struct {
			Data []item `json:"data"`
		}
		if err2 := json.Unmarshal(raw, &wrapped); err2 != nil {
			return nil, fmt.Errorf("payshiga: decode bank list: %w", err2)
		}
		items = wrapped.Data
	}
	seen := map[string]bool{}
	var out []Bank
	for _, b := range items {
		if b.BankCode == "" || b.BankName == "" || seen[b.BankCode] {
			continue
		}
		seen[b.BankCode] = true
		out = append(out, Bank{Code: b.BankCode, Name: b.BankName})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("payshiga: empty bank list")
	}
	return out, nil
}

func (p *payshiga) Transfer(ctx context.Context, req TransferReq) (TransferResult, error) {
	body := map[string]any{
		"amount": req.Amount.Amount(), "currency": string(req.Amount.Currency()),
		"accountNumber": req.AccountNumber, "bankCode": req.BankCode,
		"accountName": req.AccountName, "narration": req.Narration, "reference": req.Reference,
	}
	var out struct {
		Data struct {
			Status    string `json:"status"`
			Reference string `json:"reference"`
			ID        string `json:"id"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "POST", "/transfer", body, &out); err != nil {
		return TransferResult{}, err
	}
	return TransferResult{ProviderRef: refOr(out.Data.Reference, out.Data.ID), Status: mapPayshigaTransferStatus(out.Data.Status)}, nil
}

// VerifyTransfer re-checks a transfer by reference — mandatory before retry (external-research §1e:
// a 500/502 does NOT mean the payout failed, so we status-check to avoid double payment).
func (p *payshiga) VerifyTransfer(ctx context.Context, providerRef string) (TransferResult, error) {
	var out struct {
		Data struct {
			Status    string `json:"status"`
			Reference string `json:"reference"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "GET", "/transactions/"+providerRef, nil, &out); err != nil {
		return TransferResult{}, err
	}
	return TransferResult{ProviderRef: out.Data.Reference, Status: mapPayshigaTransferStatus(out.Data.Status)}, nil
}

func mapPayshigaTransferStatus(s string) string {
	switch strings.ToUpper(s) {
	case "SUCCESS", "SUCCESSFUL", "COMPLETED":
		return "completed"
	case "FAILED", "DECLINED", "REVERSED":
		return "failed"
	default:
		return "processing"
	}
}

// --- webhook ---

// VerifyWebhook checks the Payshiga signature: HMAC-SHA512 of the RAW body in `x-shiga-signature`,
// keyed with the secret (docs' Node sample hashes JSON.stringify(body) — that is WRONG; we use raw
// bytes, per external-research §1i). [VERIFY: dashboard webhook-secret vs api-key as the key.]
func (p *payshiga) VerifyWebhook(ctx context.Context, raw []byte, headers map[string]string) (WebhookEvent, error) {
	sig := headerLookup(headers, "x-shiga-signature")
	if !verifyHMACSHA512(p.webhookSecret, raw, sig) {
		return WebhookEvent{Verified: false}, nil
	}
	var body struct {
		Event string `json:"event"`
		Data  struct {
			ID        string `json:"id"`
			Reference string `json:"reference"`
			Amount    int64  `json:"amount"`
			Currency  string `json:"currency"`
			Status    string `json:"status"`
			// #18 method detail. [VERIFY: Payshiga's exact field names for the masked card/bank detail
			// on a charge webhook — these are the common shape; confirm against a real payload and
			// adjust the json tags. An unknown shape simply leaves Auth nil (no fabrication).]
			Card struct {
				Last4 string `json:"last4"`
				Brand string `json:"brand"`
			} `json:"card"`
			Bank string `json:"bankName"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return WebhookEvent{Verified: false}, err
	}
	cur := money.Currency(body.Data.Currency)
	if body.Data.Currency == "" {
		cur = money.NGN
	}
	ev := WebhookEvent{
		Kind:       mapPayshigaEvent(body.Event),
		Reference:  body.Data.Reference,
		ProviderID: refOr(body.Data.Reference, body.Data.ID),
		Amount:     money.New(body.Data.Amount, cur),
		Verified:   true,
	}
	if d := (PaymentAuthDetail{CardBrand: strings.ToLower(body.Data.Card.Brand), CardLast4: body.Data.Card.Last4, BankName: body.Data.Bank}); d != (PaymentAuthDetail{}) {
		ev.Auth = &d
	}
	return ev, nil
}

func mapPayshigaEvent(e string) string {
	switch e {
	case "charge.success":
		return "charge.success"
	case "charge.failed":
		return "charge.failed"
	case "transfer.success":
		return "transfer.success"
	case "transfer.failed":
		return "transfer.failed"
	default:
		return e
	}
}

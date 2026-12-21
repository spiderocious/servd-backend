package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"servd/backend/internal/platform/money"
)

// paystack is the real Paystack PaymentProvider (RFC §6a.i, external-research §2). Thin typed client
// over api.paystack.co: Bearer secret-key auth, kobo amounts (integer minor units), verify-first by
// design (GET /transaction/verify/:reference is the canonical settle check — exactly the poll-first
// signal Servd wants). Vendor shapes map to our types here; nothing Paystack-specific leaks past.
//
// VERIFY-against-sandbox items (flagged in external-research, confirm before trusting for real money):
//   - the webhook signing scheme: classic is HMAC-SHA512 over the raw body in `x-paystack-signature`;
//     a newer Svix-style `paystack-signature` + `whsec_` secret may apply to the account. We verify
//     the classic scheme; if the account uses the new one, swap VerifyWebhook's header/secret.
//   - CreateCardSetup: Paystack has no "add card without charging" primitive; we initialize a minimal
//     transaction to capture a reusable authorization_code. The exact min amount / refund policy for
//     the confirming charge is a product+sandbox decision (left as a TODO-amount here).
type paystack struct {
	http          *payHTTP
	secretKey     string
	webhookSecret string // defaults to secretKey for the classic HMAC scheme
	callbackURL   string // where Paystack redirects the payer after a hosted checkout
	log           *slog.Logger
}

// PaystackConfig configures the client. SecretKey is required; an empty key means "do not register"
// (the composition root skips registration, so mock stays the default). WebhookSecret defaults to
// SecretKey (classic scheme). BaseURL defaults to the public host.
type PaystackConfig struct {
	SecretKey     string
	WebhookSecret string
	BaseURL       string
	CallbackURL   string
}

// NewPaystack builds the client, or returns (nil,false) when no secret key is configured.
func NewPaystack(cfg PaystackConfig, log *slog.Logger) (*paystack, bool) {
	if strings.TrimSpace(cfg.SecretKey) == "" {
		return nil, false
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = "https://api.paystack.co"
	}
	whsec := cfg.WebhookSecret
	if whsec == "" {
		whsec = cfg.SecretKey // classic scheme signs with the secret key
	}
	key := cfg.SecretKey
	h := newPayHTTP("paystack", base, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+key) }, log)
	return &paystack{http: h, secretKey: cfg.SecretKey, webhookSecret: whsec, callbackURL: cfg.CallbackURL, log: log}, true
}

func (p *paystack) Name() string { return "paystack" }

// --- charges ---

func (p *paystack) CreateCharge(ctx context.Context, req ChargeReq) (ChargeResult, error) {
	body := map[string]any{
		"reference": req.Reference,
		"amount":    req.Amount.Amount(), // kobo
		"email":     req.Email,
		"currency":  string(req.Amount.Currency()),
		"metadata":  req.Metadata,
	}
	if p.callbackURL != "" {
		body["callback_url"] = p.callbackURL
	}
	var out struct {
		Status bool `json:"status"`
		Data   struct {
			AuthorizationURL string `json:"authorization_url"`
			Reference        string `json:"reference"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "POST", "/transaction/initialize", body, &out); err != nil {
		return ChargeResult{}, err
	}
	return ChargeResult{
		ProviderRef: out.Data.Reference,
		Status:      "pending", // initialize only starts it; VerifyCharge/webhook settles it
		HostedURL:   out.Data.AuthorizationURL,
	}, nil
}

// VerifyCharge is Paystack's canonical settle check: GET /transaction/verify/:reference. ref is our
// reference (what we send on initialize and store as provider_ref). This is the poll-first primary.
func (p *paystack) VerifyCharge(ctx context.Context, ref string) (ChargeResult, error) {
	var out struct {
		Status bool `json:"status"`
		Data   struct {
			Status        string `json:"status"` // success | failed | abandoned | ongoing | pending
			Reference     string `json:"reference"`
			Authorization struct {
				AuthorizationCode string `json:"authorization_code"`
				Last4             string `json:"last4"`
				CardType          string `json:"card_type"`
				Bank              string `json:"bank"`
			} `json:"authorization"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "GET", "/transaction/verify/"+ref, nil, &out); err != nil {
		return ChargeResult{}, err
	}
	res := ChargeResult{
		ProviderRef: out.Data.Reference,
		Status:      mapPaystackChargeStatus(out.Data.Status),
		AuthRef:     out.Data.Authorization.AuthorizationCode,
	}
	if d := (PaymentAuthDetail{CardBrand: strings.ToLower(out.Data.Authorization.CardType), CardLast4: out.Data.Authorization.Last4, BankName: out.Data.Authorization.Bank}); d != (PaymentAuthDetail{}) {
		res.Auth = &d // #18
	}
	return res, nil
}

func mapPaystackChargeStatus(s string) string {
	switch strings.ToLower(s) {
	case "success":
		return "successful"
	case "failed", "abandoned", "reversed":
		return "failed"
	default:
		return "pending" // ongoing / pending / anything else → keep polling
	}
}

// ChargeAuthorization charges a stored authorization_code (recurring — the subscription scheduler).
func (p *paystack) ChargeAuthorization(ctx context.Context, req AuthChargeReq) (ChargeResult, error) {
	body := map[string]any{
		"reference":          req.Reference,
		"authorization_code": req.AuthRef,
		"amount":             req.Amount.Amount(),
		"currency":           string(req.Amount.Currency()),
	}
	var out struct {
		Status bool `json:"status"`
		Data   struct {
			Status    string `json:"status"`
			Reference string `json:"reference"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "POST", "/transaction/charge_authorization", body, &out); err != nil {
		return ChargeResult{}, err
	}
	return ChargeResult{ProviderRef: out.Data.Reference, Status: mapPaystackChargeStatus(out.Data.Status)}, nil
}

// CreateCardSetup captures a reusable authorization by initializing a minimal transaction; the
// hosted page tokenizes the card and the authorization_code arrives on verify / the webhook. [VERIFY
// the confirming-charge amount + auto-refund policy against sandbox — see RFC §6e.i.]
func (p *paystack) CreateCardSetup(ctx context.Context, req CardSetupReq) (CardSetupResult, error) {
	body := map[string]any{
		"reference": req.Reference,
		"amount":    5000, // TODO-amount: a small confirming charge (₦50) to prove the card; refund after. VERIFY.
		"email":     req.Email,
		"metadata":  req.Metadata,
		"channels":  []string{"card"},
	}
	if p.callbackURL != "" {
		body["callback_url"] = p.callbackURL
	}
	var out struct {
		Data struct {
			AuthorizationURL string `json:"authorization_url"`
			Reference        string `json:"reference"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "POST", "/transaction/initialize", body, &out); err != nil {
		return CardSetupResult{}, err
	}
	// AuthRef is empty here — it arrives on the card-setup webhook / a later verify of this reference.
	return CardSetupResult{HostedURL: out.Data.AuthorizationURL, Reference: out.Data.Reference}, nil
}

// --- refunds ---

func (p *paystack) Refund(ctx context.Context, req RefundReq) (RefundResult, error) {
	body := map[string]any{"transaction": req.ProviderRef}
	if req.Amount.Amount() > 0 {
		body["amount"] = req.Amount.Amount() // partial refund; omit for full
	}
	var out struct {
		Status bool `json:"status"`
		Data   struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "POST", "/refund", body, &out); err != nil {
		return RefundResult{}, err
	}
	st := "successful"
	if !out.Status {
		st = "failed"
	}
	return RefundResult{ProviderRef: req.ProviderRef, Status: st}, nil
}

// --- payouts / transfers ---

func (p *paystack) ResolveAccount(ctx context.Context, q AccountQuery) (AccountName, error) {
	var out struct {
		Status bool `json:"status"`
		Data   struct {
			AccountName string `json:"account_name"`
		} `json:"data"`
	}
	path := fmt.Sprintf("/bank/resolve?account_number=%s&bank_code=%s", q.AccountNumber, q.BankCode)
	if err := p.http.do(ctx, "GET", path, nil, &out); err != nil {
		if isNotFoundAccountErr(err) {
			return AccountName{Resolved: false}, nil
		}
		return AccountName{Resolved: false}, err
	}
	return AccountName{AccountName: out.Data.AccountName, Resolved: out.Data.AccountName != ""}, nil
}

// ListBanks reads Paystack's NGN bank list (GET /bank) using its cursor pagination (`use_cursor=true`,
// follow `meta.next` until it's empty) so the whole list is fetched however many pages it spans. Only
// active, non-deleted NUBAN banks that support transfers are returned (mobile-money / non-bank
// institutions can't take a payout), de-duplicated by code. (Without `use_cursor` Paystack ignores
// page/perPage and dumps everything in one response — cursor mode is the documented, deterministic path.)
func (p *paystack) ListBanks(ctx context.Context, currency string) ([]Bank, error) {
	const (
		perPage  = 100
		maxPages = 30 // hard stop: ~3000 banks is far beyond reality; guards a cursor that never ends
	)
	seen := map[string]bool{}
	var out []Bank
	next := ""
	for page := 0; page < maxPages; page++ {
		var res struct {
			Status bool `json:"status"`
			Data   []struct {
				Name      string `json:"name"`
				Code      string `json:"code"`
				Active    bool   `json:"active"`
				IsDeleted bool   `json:"is_deleted"`
				Type      string `json:"type"`
				// SupportsTransfer is a pointer so an absent field (older API shapes) isn't read as false.
				SupportsTransfer *bool `json:"supports_transfer"`
			} `json:"data"`
			Meta struct {
				Next *string `json:"next"`
			} `json:"meta"`
		}
		path := fmt.Sprintf("/bank?currency=%s&use_cursor=true&perPage=%d", currency, perPage)
		if next != "" {
			path += "&next=" + url.QueryEscape(next)
		}
		if err := p.http.do(ctx, "GET", path, nil, &res); err != nil {
			return nil, err
		}
		for _, b := range res.Data {
			if !b.Active || b.IsDeleted || b.Code == "" || b.Name == "" || seen[b.Code] {
				continue
			}
			if b.Type != "" && b.Type != "nuban" {
				continue
			}
			if b.SupportsTransfer != nil && !*b.SupportsTransfer {
				continue // can't receive a payout
			}
			seen[b.Code] = true
			out = append(out, Bank{Code: b.Code, Name: b.Name})
		}
		if res.Meta.Next == nil || *res.Meta.Next == "" || *res.Meta.Next == next {
			break
		}
		next = *res.Meta.Next
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("paystack: empty bank list")
	}
	return out, nil
}

// Transfer creates a recipient then issues the transfer. Two calls, but keyed on our reference so a
// safe retry doesn't double-pay (verify-before-retry handled by VerifyTransfer, RFC §6f.iv).
func (p *paystack) Transfer(ctx context.Context, req TransferReq) (TransferResult, error) {
	var rec struct {
		Status bool `json:"status"`
		Data   struct {
			RecipientCode string `json:"recipient_code"`
		} `json:"data"`
	}
	recBody := map[string]any{
		"type": "nuban", "name": req.AccountName, "account_number": req.AccountNumber,
		"bank_code": req.BankCode, "currency": string(req.Amount.Currency()),
	}
	if err := p.http.do(ctx, "POST", "/transferrecipient", recBody, &rec); err != nil {
		return TransferResult{}, err
	}
	var tr struct {
		Status bool `json:"status"`
		Data   struct {
			Status       string `json:"status"`
			TransferCode string `json:"transfer_code"`
			Reference    string `json:"reference"`
		} `json:"data"`
	}
	trBody := map[string]any{
		"source": "balance", "amount": req.Amount.Amount(), "recipient": rec.Data.RecipientCode,
		"reference": req.Reference, "reason": req.Narration,
	}
	if err := p.http.do(ctx, "POST", "/transfer", trBody, &tr); err != nil {
		return TransferResult{}, err
	}
	return TransferResult{ProviderRef: refOr(tr.Data.Reference, tr.Data.TransferCode), Status: mapPaystackTransferStatus(tr.Data.Status)}, nil
}

func (p *paystack) VerifyTransfer(ctx context.Context, providerRef string) (TransferResult, error) {
	var out struct {
		Data struct {
			Status    string `json:"status"`
			Reference string `json:"reference"`
		} `json:"data"`
	}
	if err := p.http.do(ctx, "GET", "/transfer/verify/"+providerRef, nil, &out); err != nil {
		return TransferResult{}, err
	}
	return TransferResult{ProviderRef: out.Data.Reference, Status: mapPaystackTransferStatus(out.Data.Status)}, nil
}

func mapPaystackTransferStatus(s string) string {
	switch strings.ToLower(s) {
	case "success":
		return "completed"
	case "failed", "reversed":
		return "failed"
	default:
		return "processing"
	}
}

// --- webhook ---

// VerifyWebhook checks the classic Paystack signature: HMAC-SHA512 of the raw body in the
// `x-paystack-signature` header, keyed with the secret. [VERIFY: if the account uses the newer
// `paystack-signature` + whsec_ scheme, switch the header name + secret here.]
func (p *paystack) VerifyWebhook(ctx context.Context, raw []byte, headers map[string]string) (WebhookEvent, error) {
	sig := headerLookup(headers, "x-paystack-signature")
	if !verifyHMACSHA512(p.webhookSecret, raw, sig) {
		return WebhookEvent{Verified: false}, nil
	}
	var body struct {
		Event string `json:"event"`
		Data  struct {
			Reference     string `json:"reference"`
			Amount        int64  `json:"amount"`
			Currency      string `json:"currency"`
			Channel       string `json:"channel"` // card | bank | ussd | bank_transfer
			Authorization struct {
				Last4    string `json:"last4"`
				CardType string `json:"card_type"` // e.g. "visa"
				Bank     string `json:"bank"`      // e.g. "Guaranty Trust Bank"
			} `json:"authorization"`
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
		Kind:       mapPaystackEvent(body.Event),
		Reference:  body.Data.Reference,
		ProviderID: body.Data.Reference, // Paystack keys charges on reference
		Amount:     money.New(body.Data.Amount, cur),
		Verified:   true,
	}
	// #18: lift the masked method detail Paystack reports (last-4 + card brand, or the sending bank).
	if d := (PaymentAuthDetail{CardBrand: strings.ToLower(body.Data.Authorization.CardType), CardLast4: body.Data.Authorization.Last4, BankName: body.Data.Authorization.Bank}); d != (PaymentAuthDetail{}) {
		ev.Auth = &d
	}
	return ev, nil
}

func mapPaystackEvent(e string) string {
	switch e {
	case "charge.success":
		return "charge.success"
	case "transfer.success":
		return "transfer.success"
	case "transfer.failed", "transfer.reversed":
		return "transfer.failed"
	case "refund.processed":
		return "refund.success"
	default:
		return e
	}
}

func refOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

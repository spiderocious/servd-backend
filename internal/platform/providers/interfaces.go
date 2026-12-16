// Provider interfaces (RFC §4f.i). Narrow by capability. Vendor amounts normalise to Money and
// vendor errors to our SV-… codes inside each real impl; no vendor quirk leaks past these seams.
package providers

import (
	"context"

	"servd/backend/internal/platform/money"
)

// OtpSender delivers a one-time code over a channel (SMS/WhatsApp/email). The code itself lives
// in Redis; this only transmits it.
type OtpSender interface {
	SendOTP(ctx context.Context, to Recipient, code string) error
	Name() string
}

// Recipient is a channel + address for an OTP.
type Recipient struct {
	Channel string // "sms" | "whatsapp" | "email"
	Address string // phone or email
}

// Emailer sends a transactional email (distinct from the notify package's higher-level booking
// emails — this is the raw provider seam).
type Emailer interface {
	SendEmail(ctx context.Context, msg Email) error
	Name() string
}

// Email is a minimal transactional email.
type Email struct {
	To      []string
	Subject string
	HTML    string
	Text    string
}

// PaymentProvider is the one payment interface (RFC §6a); Payshiga/Paystack/mock satisfy it.
// Capability gaps (Payshiga has no native subscriptions) live in OUR code, not here — so there is
// deliberately no CreateSubscription.
type PaymentProvider interface {
	CreateCharge(ctx context.Context, req ChargeReq) (ChargeResult, error)
	ChargeAuthorization(ctx context.Context, req AuthChargeReq) (ChargeResult, error) // recurring
	Refund(ctx context.Context, req RefundReq) (RefundResult, error)
	VerifyWebhook(ctx context.Context, raw []byte, headers map[string]string) (WebhookEvent, error)
	// Payouts (RFC §6h). ResolveAccount is the name-enquiry shown before a manager approves;
	// Transfer executes the payout; VerifyTransfer re-checks state for verify-before-retry.
	ResolveAccount(ctx context.Context, q AccountQuery) (AccountName, error)
	Transfer(ctx context.Context, req TransferReq) (TransferResult, error)
	VerifyTransfer(ctx context.Context, providerRef string) (TransferResult, error)
	Name() string
}

type ChargeReq struct {
	Reference string
	Amount    money.Money
	Email     string
	Metadata  map[string]string
}
type ChargeResult struct {
	ProviderRef string
	Status      string // "pending" | "successful" | "failed"
	AuthRef     string // card-authorization reference for recurring (card-auth)
	HostedURL   string // where to send the payer (pay-before)
}
type AuthChargeReq struct {
	Reference string
	AuthRef   string
	Amount    money.Money
}
type RefundReq struct {
	ProviderRef string
	Amount      money.Money
}
type RefundResult struct {
	ProviderRef string
	Status      string
}
type WebhookEvent struct {
	Kind      string // e.g. "charge.success"
	Reference string
	ProviderID string
	Amount    money.Money
	Verified  bool
}

// AccountQuery is a name-enquiry request (RFC §6h): resolve bank+account → account holder name.
type AccountQuery struct {
	BankCode      string
	AccountNumber string
}
type AccountName struct {
	AccountName string
	Resolved    bool
}
type TransferReq struct {
	Reference     string // our idempotency key, echoed back by the provider
	Amount        money.Money
	BankCode      string
	AccountNumber string
	AccountName   string
	Narration     string
}
type TransferResult struct {
	ProviderRef string
	Status      string // "processing" | "completed" | "failed"
	ReceiptURL  string
	FailReason  string
}

// Bank is one entry of the name-enquiry bank list (RFC: /ref/banks).
type Bank struct {
	Code string
	Name string
}

// MenuVision extracts dishes from a photo of a paper menu (AI-Snap, RFC §9a.xiv).
type MenuVision interface {
	Extract(ctx context.Context, imageURL string) (VisionResult, error)
	Name() string
}
type VisionResult struct {
	Dishes []ExtractedDish
}
type ExtractedDish struct {
	Name       string
	PriceMinor int64
	Confidence float64
}

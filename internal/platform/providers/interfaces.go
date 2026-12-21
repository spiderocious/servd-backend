// Provider interfaces (RFC §4f.i). Narrow by capability. Vendor amounts normalise to Money and
// vendor errors to our SV-… codes inside each real impl; no vendor quirk leaks past these seams.
package providers

import (
	"context"
	"encoding/json"
	"time"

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
	// VerifyCharge polls the provider for the current status of a charge, by the provider ref we
	// stored at initiate (or our own reference when the provider keys on that). It is the poll-first
	// counterpart of the charge.success webhook: the worker reconcile ticker and the on-demand
	// "I've paid" verify both call it, and a verified webhook triggers it too — so a charge settles
	// from polling even if no webhook ever arrives. The result maps to the same ChargeResult.
	VerifyCharge(ctx context.Context, ref string) (ChargeResult, error)
	// CreateCardSetup opens a hosted "add card" page so a reusable card-authorization token reaches
	// us without the raw PAN/CVV ever touching the frontend or backend (FLAG-02). The provider's
	// hosted page tokenizes the card and returns an AuthRef (on the result, or via a card-setup
	// webhook) that the subscription module stores for recurring renewal charges.
	CreateCardSetup(ctx context.Context, req CardSetupReq) (CardSetupResult, error)
	Refund(ctx context.Context, req RefundReq) (RefundResult, error)
	VerifyWebhook(ctx context.Context, raw []byte, headers map[string]string) (WebhookEvent, error)
	// Payouts (RFC §6h). ResolveAccount is the name-enquiry shown before a manager approves;
	// Transfer executes the payout; VerifyTransfer re-checks state for verify-before-retry.
	ResolveAccount(ctx context.Context, q AccountQuery) (AccountName, error)
	// ListBanks returns the provider's own bank list for a currency (NGN today). The codes are the
	// ones THIS provider's ResolveAccount/Transfer accept, so the payout-account form must be driven
	// by it rather than a hardcoded table.
	ListBanks(ctx context.Context, currency string) ([]Bank, error)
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
	// Amount is the amount the provider reports for this charge, when it returns one on a verify
	// (Bachs's retrieved checkout carries amount+currency). The zero value means "not reported" —
	// a provider that does not surface a verified amount leaves this unset, and the reconcile guard
	// skips the amount check for it. When it IS set, the reconcile path refuses to settle unless it
	// matches the amount Servd stored for the payment (the docs' "match amount before fulfilling").
	Amount money.Money
	// Auth is the masked method detail the provider reports on a verified charge (#18) — the primary
	// settle path is poll-first (VerifyCharge), so the detail must ride here, not only on the webhook.
	// nil when none is reported.
	Auth *PaymentAuthDetail
}
type AuthChargeReq struct {
	Reference string
	AuthRef   string
	Amount    money.Money
}

// CardSetupReq opens a hosted add-card session for a business (FLAG-02). No amount — this authorizes
// a card for future recurring charges, it does not charge now (a provider that needs a token-charge
// to tokenize does a tiny auth-and-void behind its own hosted page; that stays the provider's concern).
type CardSetupReq struct {
	Reference string // our correlation id, echoed back on the card-setup webhook
	Email     string
	Metadata  map[string]string // e.g. {"businessId": "..."} so the webhook can be correlated
}

// CardSetupResult is where to send the owner to enter their card, and (when the provider returns it
// synchronously) the reusable AuthRef. For providers that only deliver the AuthRef via a later
// card-setup webhook, AuthRef is empty here and arrives on the webhook instead.
type CardSetupResult struct {
	HostedURL string // where to send the owner to enter their card
	Reference string // the provider's reference for this setup
	AuthRef   string // reusable card-authorization token, when returned synchronously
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
	Kind       string // e.g. "charge.success"
	Reference  string
	ProviderID string
	Amount     money.Money
	Verified   bool
	// Auth is the method detail the provider reports for a successful charge (#18): card brand +
	// last-4, the sending bank for a transfer, the USSD short-code. nil when the provider reports
	// none (or the method carries no such detail, e.g. cash). Never the full PAN/CVV — a provider
	// returns at most the masked last-4.
	Auth *PaymentAuthDetail
}

// PaymentAuthDetail is the masked, display-only method detail persisted on a payment (#18). Every
// field is optional; only what the provider actually reports is set.
type PaymentAuthDetail struct {
	CardBrand string // e.g. "visa", "mastercard"
	CardLast4 string // last 4 digits only
	BankName  string // e.g. "GTBank" (transfer)
	UssdCode  string // e.g. "*737#" (USSD)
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

// BlobStorage hands a client a short-lived target to upload a file directly to object storage, and
// the stable ref/URL that upload will have afterwards (FLAG-14). This is the primitive AI-Snap's
// imageRefs needs: a photo the owner takes becomes an objectRef/publicURL the client passes to
// CreateJob, and MenuVision.Extract then reads it back. The upload bytes never pass through the API
// (presigned-URL pattern) — the API only mints the target and records the ref. Real impls wrap S3/
// R2/GCS; the mock returns a deterministic local target so the whole flow is testable in dev.
type BlobStorage interface {
	// PresignUpload returns where the client PUTs the bytes (UploadURL + Method + Headers) and the
	// ObjectRef/PublicURL that upload will be reachable at afterwards.
	PresignUpload(ctx context.Context, req UploadRequest) (UploadTarget, error)
	// PutObject uploads bytes the SERVER produced (not a client) directly to object storage under
	// `ref`, with the given content type. Used by the report-export worker to store a rendered PDF.
	PutObject(ctx context.Context, ref, contentType string, body []byte) error
	// PresignDownload mints a short-lived GET URL for an existing object `ref` (the owner's report
	// download link). ttl bounds how long the link stays valid.
	PresignDownload(ctx context.Context, ref string, ttl time.Duration) (string, error)
	Name() string
}

// UploadRequest describes the file the client wants to upload.
type UploadRequest struct {
	BusinessID  string // scopes the object key, so one tenant's uploads never collide with another's
	Kind        string // logical bucket/prefix, e.g. "aisnap" | "menu-photo" — validated by the caller
	ContentType string // e.g. "image/jpeg"; the real impl may sign it into the upload policy
	Ext         string // file extension without the dot, e.g. "jpg"
}

// UploadTarget is the presigned destination plus the ref the object will have after upload.
type UploadTarget struct {
	UploadURL string            // where the client PUTs the bytes
	Method    string            // usually "PUT"
	Headers   map[string]string // headers the client must echo on the upload (e.g. Content-Type)
	ObjectRef string            // the stable storage key (what we persist)
	PublicURL string            // the URL the object is readable at (what imageRefs / MenuVision use)
	ExpiresIn int               // seconds the UploadURL stays valid
}

// MenuVision extracts dishes from a photo of a paper menu (AI-Snap, RFC §9a.xiv).
//
// Deprecated: sprint-008 RFC-002 replaces this with AIProvider as the registry seam — AI capabilities
// now go through AIService (which owns validation + retry), and the provider returns RAW JSON rather
// than a pre-shaped result. The type is kept only so a transitional reference compiles; new code uses
// AIProvider. VisionResult/ExtractedDish remain the shape the aisnap extract-folding understands.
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

// AIProvider is the single seam every AI capability goes through (sprint-008 RFC-002). A provider
// (Anthropic today, mock always, OpenAI later) implements one method per structured task; callers
// hold AIService, never a concrete provider, so no caller names Anthropic. Each method returns RAW
// decoded JSON bytes + token usage; VALIDATION lives in AIService, not the provider, so every provider
// is validated identically and the 3-attempt retry policy is enforced once for all of them.
type AIProvider interface {
	// ExtractMenu asks the model (tool-use / forced JSON) to read a menu image and return dishes.
	// Returns the raw JSON the model produced for the tool call (NOT yet validated) + usage.
	ExtractMenu(ctx context.Context, req MenuExtractRequest) (AIRawResult, error)
	Name() string
}

// MenuExtractRequest is the input to a menu extraction: the source image + context that shapes the
// prompt. Currency is display context only (we still parse prices to int64 minor units).
type MenuExtractRequest struct {
	ImageURL string // the uploaded source image (public URL from BlobStorage)
	Currency string // price-unit context for the model (display only; we parse to minor units)
	Hint     string // optional owner hint ("this is a drinks menu")
}

// AIRawResult is a provider's unvalidated structured output + token usage. The JSON is the model's
// tool_use input (or JSON block); AIService validates it against the strict schema before any caller
// sees domain data.
type AIRawResult struct {
	JSON       json.RawMessage // the model's structured output — NOT yet validated
	Model      string
	InputToks  int
	OutputToks int
}

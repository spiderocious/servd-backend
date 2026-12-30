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
	// EnsureDestination registers (or reuses) a payout destination AND resolves the account holder's
	// name in ONE call (sprint 016). For a destination-object provider (Bachs) it creates the object
	// (POST /v1/payouts/destinations) and reads BOTH the provider id and the resolved name from the
	// same response. For a provider with no destination-object concept (Payshiga/Paystack) it resolves
	// the name its own way (name-enquiry) and returns an empty ProviderDestinationID. Callers treat an
	// empty id as "not applicable", never an error. This is what the add-account flow calls at step 1.
	EnsureDestination(ctx context.Context, q DestinationQuery) (Destination, error)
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
	// ChargeID is a SECOND identifier some providers return alongside ProviderRef, used as the refund
	// key when it differs from the settle/verify id (Bachs: ProviderRef=checkout_id "chk_...",
	// ChargeID=charge id "ch_..." from charge.payment_id). Empty for providers whose single
	// ProviderRef is also their refund key (Payshiga/Paystack). Sprint 016.
	ChargeID string
}
type AuthChargeReq struct {
	Reference string
	AuthRef   string
	// CustomerRef is the provider's customer id for an off-session charge of a saved card, when the
	// provider keys a stored card on (customer, payment_method) rather than a single token (Bachs:
	// cust_...). Empty for providers that recur on AuthRef alone (Payshiga/Paystack). Sprint 016.
	CustomerRef string
	Amount      money.Money
}

// CardSetupReq opens a hosted add-card session for a business (FLAG-02). ChargeNow (sprint 016) is the
// amount to charge RIGHT NOW as part of establishing the reusable card — an ordinary charge, not a
// module-invented "validation fee". A provider with a zero-amount tokenization (Payshiga/Paystack today)
// may ignore it; Bachs has no zero-amount NGN card-save, so it charges ChargeNow via the save-while-pay
// checkout. Zero ChargeNow ⇒ "save only, don't charge" where the provider supports it.
type CardSetupReq struct {
	Reference string // our correlation id, echoed back on the card-setup webhook
	Email     string
	Metadata  map[string]string // e.g. {"businessId": "..."} so the webhook can be correlated
	ChargeNow money.Money       // amount to charge now while establishing the card (sprint 016)
}

// CardSetupResult is where to send the owner to enter their card, and (when the provider returns it
// synchronously) the reusable AuthRef. For providers that only deliver the AuthRef via a later
// card-setup webhook, AuthRef is empty here and arrives on the webhook instead.
type CardSetupResult struct {
	HostedURL    string // where to send the owner to enter their card
	Reference    string // the provider's reference for this setup
	AuthRef      string // reusable card-authorization token, when returned synchronously
	CustomerRef  string // provider customer id (Bachs cust_...); empty for Payshiga/Paystack (sprint 016)
	ChargeStatus string // "charged" | "pending" | "failed" — the ChargeNow charge's state (sprint 016)
}
type RefundReq struct {
	ProviderRef string
	Amount      money.Money
	// Reference is a unique id for THIS refund attempt. Bachs's /v1/refunds requires it; Payshiga/
	// Paystack ignore it when unset. Sprint 016.
	Reference string
}
type RefundResult struct {
	ProviderRef string
	Status      string
}
// Webhook event kinds a provider maps its native events onto. Charge events use "charge.success"/
// "charge.failed" (handled by the payment module); a card-setup completion (a reusable card was
// established, Bachs payment_method.saved) uses this kind and is routed to the subscription module
// (sprint 016).
const WebhookKindCardSetupComplete = "card.setup_complete"

type WebhookEvent struct {
	Kind       string // e.g. "charge.success"
	Reference  string
	ProviderID string
	// ChargeID is a SECOND identifier (the refund key) when it differs from ProviderID — see
	// ChargeResult.ChargeID. Empty for Payshiga/Paystack. Sprint 016.
	ChargeID string
	Amount   money.Money
	Verified bool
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
	// ProviderDestinationID is the pre-registered destination object to pay to (Bachs pd_...). Empty ⇒
	// the provider pays to the raw BankCode/AccountNumber instead (Payshiga/Paystack). Sprint 016.
	ProviderDestinationID string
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

// DestinationQuery is what EnsureDestination needs to register (and resolve) a payout destination
// (sprint 016).
type DestinationQuery struct {
	BankCode      string
	AccountNumber string
	Currency      string // NGN today; carried for forward-compat, not acted on yet
}

// Destination is the result of EnsureDestination (sprint 016). ProviderDestinationID is empty for a
// provider with no destination-object concept — callers treat an empty id as "not applicable".
type Destination struct {
	ProviderDestinationID string // Bachs "pd_..."; empty for Payshiga/Paystack
	AccountName           string // the provider's resolved account holder name
	Usable                bool   // whether the destination is ready to receive a payout now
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

// Scriptable mock providers (RFC §4f.iv) — first-class, not an afterthought. Each logs every
// call with the trace_id and can be scripted to return success / failure / pending / timeout /
// a specific outcome, so every branch is reachable with no live vendor (dev, CI, demos). Because
// provider selection is GLOBAL (1g.ii), flipping to a mock is a platform-wide test pass.
package providers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/money"
)

// Outcome scripts what a mock should do on its next call(s).
type Outcome string

const (
	OutcomeSuccess Outcome = "success"
	OutcomeFailure Outcome = "failure"
	OutcomePending Outcome = "pending"
)

// script holds the forced outcome for a mock; default success.
type script struct {
	mu      sync.Mutex
	outcome Outcome
}

func (s *script) set(o Outcome) { s.mu.Lock(); s.outcome = o; s.mu.Unlock() }
func (s *script) get() Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.outcome == "" {
		return OutcomeSuccess
	}
	return s.outcome
}

// --- mock OtpSender ---

type MockOtp struct {
	log *slog.Logger
	s   script
}

func NewMockOtp(log *slog.Logger) *MockOtp { return &MockOtp{log: log} }
func (m *MockOtp) Name() string            { return "mock" }
func (m *MockOtp) Script(o Outcome)        { m.s.set(o) }

func (m *MockOtp) SendOTP(ctx context.Context, to Recipient, code string) error {
	// Log loudly — the code is a dev convenience here; a real sender would never log it.
	logging.FromContext(ctx, m.log).Info("mock OTP send",
		"channel", to.Channel, "to", mask(to.Address), "code", code, "outcome", m.s.get())
	if m.s.get() == OutcomeFailure {
		return fmt.Errorf("mock otp: scripted failure")
	}
	return nil
}

// --- mock Emailer ---

type MockEmail struct {
	log *slog.Logger
	s   script
}

func NewMockEmail(log *slog.Logger) *MockEmail { return &MockEmail{log: log} }
func (m *MockEmail) Name() string              { return "mock" }
func (m *MockEmail) Script(o Outcome)          { m.s.set(o) }

func (m *MockEmail) SendEmail(ctx context.Context, msg Email) error {
	logging.FromContext(ctx, m.log).Info("mock email send",
		"to", msg.To, "subject", msg.Subject, "outcome", m.s.get())
	if m.s.get() == OutcomeFailure {
		return fmt.Errorf("mock email: scripted failure")
	}
	return nil
}

// --- mock PaymentProvider ---

type MockPayment struct {
	log *slog.Logger
	s   script
	// optional scripted verify-amount (see ScriptVerifyAmount); guarded by vamu.
	vamu         sync.Mutex
	verifyAmount int64
	verifyCur    money.Currency
	verifyAuth   *PaymentAuthDetail // optional scripted #18 method detail returned by VerifyCharge
}

func NewMockPayment(log *slog.Logger) *MockPayment { return &MockPayment{log: log} }
func (m *MockPayment) Name() string                { return "mock" }
func (m *MockPayment) Script(o Outcome)            { m.s.set(o) }

// ScriptVerifyAmount forces VerifyCharge to report a verified amount on a successful outcome, so the
// reconcile amount-mismatch guard (which only triggers when the provider surfaces a non-zero amount
// that differs from the stored one — e.g. a retrieved Bachs checkout) is exercisable in tests.
// amountMinor <= 0 (the default) leaves the amount unset, preserving the original behaviour.
func (m *MockPayment) ScriptVerifyAmount(amountMinor int64, cur money.Currency) {
	m.vamu.Lock()
	m.verifyAmount, m.verifyCur = amountMinor, cur
	m.vamu.Unlock()
}

// ScriptVerifyAuth forces VerifyCharge to report masked method detail on a successful outcome (#18),
// so the poll-first capture path's persistence of card last-4 / bank / USSD is exercisable in tests.
// nil (the default) leaves it unset.
func (m *MockPayment) ScriptVerifyAuth(d *PaymentAuthDetail) {
	m.vamu.Lock()
	m.verifyAuth = d
	m.vamu.Unlock()
}

func (m *MockPayment) CreateCharge(ctx context.Context, req ChargeReq) (ChargeResult, error) {
	logging.FromContext(ctx, m.log).Info("mock charge",
		"ref", req.Reference, "amount", req.Amount.Amount(), "outcome", m.s.get())
	switch m.s.get() {
	case OutcomeFailure:
		return ChargeResult{ProviderRef: "mock_" + req.Reference, Status: "failed"}, nil
	case OutcomePending:
		return ChargeResult{ProviderRef: "mock_" + req.Reference, Status: "pending",
			HostedURL: "https://mock.pay/" + req.Reference}, nil
	default:
		return ChargeResult{ProviderRef: "mock_" + req.Reference, Status: "successful",
			AuthRef: "mockauth_" + req.Reference, HostedURL: "https://mock.pay/" + req.Reference}, nil
	}
}

func (m *MockPayment) CreateCardSetup(ctx context.Context, req CardSetupReq) (CardSetupResult, error) {
	logging.FromContext(ctx, m.log).Info("mock card-setup", "ref", req.Reference, "outcome", m.s.get())
	if m.s.get() == OutcomeFailure {
		return CardSetupResult{}, fmt.Errorf("mock: card setup failed (scripted)")
	}
	// The mock returns a hosted add-card page and a reusable auth token synchronously, so the whole
	// add-card flow is exercisable in dev without a real PSP. The frontend launches HostedURL; a test
	// can treat the AuthRef as the token the hosted page produced and store it via POST /owner/billing/card.
	// CustomerRef mirrors Bachs's cust_... (synchronous); ChargeStatus reports the ChargeNow charge —
	// "charged" when an amount was asked for (the mock tokenizes + charges synchronously), else "pending".
	chargeStatus := "pending"
	if req.ChargeNow.Amount() > 0 {
		chargeStatus = "charged"
	}
	return CardSetupResult{
		HostedURL:    "https://mock.pay/setup/" + req.Reference,
		Reference:    "mock_" + req.Reference,
		AuthRef:      "mockauth_" + req.Reference,
		CustomerRef:  "mockcust_" + req.Reference,
		ChargeStatus: chargeStatus,
	}, nil
}

func (m *MockPayment) ChargeAuthorization(ctx context.Context, req AuthChargeReq) (ChargeResult, error) {
	logging.FromContext(ctx, m.log).Info("mock charge-auth", "ref", req.Reference, "outcome", m.s.get())
	switch m.s.get() {
	case OutcomeFailure:
		return ChargeResult{ProviderRef: "mock_" + req.Reference, Status: "failed"}, nil
	case OutcomePending:
		// an async card-auth settle — the poll-first reconcile/VerifyCharge finalizes it later.
		return ChargeResult{ProviderRef: "mock_" + req.Reference, Status: "pending"}, nil
	default:
		return ChargeResult{ProviderRef: "mock_" + req.Reference, Status: "successful"}, nil
	}
}

func (m *MockPayment) VerifyCharge(ctx context.Context, ref string) (ChargeResult, error) {
	logging.FromContext(ctx, m.log).Info("mock verify-charge", "ref", ref, "outcome", m.s.get())
	switch m.s.get() {
	case OutcomeFailure:
		return ChargeResult{ProviderRef: ref, Status: "failed"}, nil
	case OutcomePending:
		return ChargeResult{ProviderRef: ref, Status: "pending"}, nil
	default:
		res := ChargeResult{ProviderRef: ref, Status: "successful"}
		m.vamu.Lock()
		if m.verifyAmount > 0 {
			res.Amount = money.New(m.verifyAmount, m.verifyCur)
		}
		res.Auth = m.verifyAuth // #18 scripted method detail (nil ⇒ none)
		m.vamu.Unlock()
		// A deterministic second identifier so the charge_ref capture path (Bachs's checkout_id vs
		// charge_id split) is exercisable through the mock. Derived from the ref so it's stable.
		res.ChargeID = "mockch_" + ref
		return res, nil
	}
}

func (m *MockPayment) Refund(ctx context.Context, req RefundReq) (RefundResult, error) {
	logging.FromContext(ctx, m.log).Info("mock refund", "ref", req.ProviderRef, "outcome", m.s.get())
	if m.s.get() == OutcomeFailure {
		return RefundResult{ProviderRef: req.ProviderRef, Status: "failed"}, nil
	}
	return RefundResult{ProviderRef: req.ProviderRef, Status: "successful"}, nil
}

func (m *MockPayment) VerifyWebhook(ctx context.Context, raw []byte, headers map[string]string) (WebhookEvent, error) {
	// The mock trusts its own payloads (no signature). Real impls verify an HMAC over the raw body.
	// It parses a small envelope so a test/demo can drive a specific capture end-to-end:
	//   {"kind":"charge.success","reference":"SV-PAY-…","providerId":"mock_…","amountMinor":12345}
	// Missing fields default to a bare charge.success (the empty-ref case the handler ignores).
	var body struct {
		Kind        string `json:"kind"`
		Reference   string `json:"reference"`
		ProviderID  string `json:"providerId"`
		ChargeID    string `json:"chargeId"` // optional second id (refund key) a test can drive
		AmountMinor int64  `json:"amountMinor"`
		Currency    string `json:"currency"`
		// optional method detail (#18) a test/demo can drive end-to-end
		CardBrand string `json:"cardBrand"`
		CardLast4 string `json:"cardLast4"`
		BankName  string `json:"bankName"`
		UssdCode  string `json:"ussdCode"`
	}
	_ = json.Unmarshal(raw, &body)
	kind := body.Kind
	if kind == "" {
		kind = "charge.success"
	}
	cur := money.Currency(body.Currency)
	if body.Currency == "" {
		cur = money.NGN
	}
	ev := WebhookEvent{
		Kind: kind, Reference: body.Reference, ProviderID: body.ProviderID, ChargeID: body.ChargeID,
		Amount: money.New(body.AmountMinor, cur), Verified: true,
	}
	if d := (PaymentAuthDetail{CardBrand: body.CardBrand, CardLast4: body.CardLast4, BankName: body.BankName, UssdCode: body.UssdCode}); d != (PaymentAuthDetail{}) {
		ev.Auth = &d
	}
	return ev, nil
}

func (m *MockPayment) ResolveAccount(ctx context.Context, q AccountQuery) (AccountName, error) {
	logging.FromContext(ctx, m.log).Info("mock resolve-account",
		"bank", q.BankCode, "account", mask(q.AccountNumber), "outcome", m.s.get())
	if m.s.get() == OutcomeFailure {
		return AccountName{Resolved: false}, nil
	}
	// Deterministic fake name so tests can assert the name-enquiry round-trip.
	return AccountName{AccountName: "MOCK ACCOUNT " + q.AccountNumber, Resolved: true}, nil
}

// ListBanks serves the static NIP list (the mock has no upstream).
func (m *MockPayment) ListBanks(ctx context.Context, currency string) ([]Bank, error) {
	return StaticBanks(), nil
}

// EnsureDestination mirrors the real seam: a scripted failure means "couldn't resolve" (empty name),
// otherwise it returns a deterministic resolved name plus a fake destination id so a test can assert
// both the raw-detail path (empty id, like Payshiga/Paystack) and the destination-object path (Bachs)
// through one mock. The mock emits a pd_ id so the destination-object branch is exercisable; a test
// that wants the raw-detail path can simply ignore it.
func (m *MockPayment) EnsureDestination(ctx context.Context, q DestinationQuery) (Destination, error) {
	logging.FromContext(ctx, m.log).Info("mock ensure-destination",
		"bank", q.BankCode, "account", mask(q.AccountNumber), "outcome", m.s.get())
	if m.s.get() == OutcomeFailure {
		return Destination{Usable: false}, nil
	}
	return Destination{
		ProviderDestinationID: "mockpd_" + q.BankCode + "_" + q.AccountNumber,
		AccountName:           "MOCK ACCOUNT " + q.AccountNumber,
		Usable:                true,
	}, nil
}

func (m *MockPayment) Transfer(ctx context.Context, req TransferReq) (TransferResult, error) {
	logging.FromContext(ctx, m.log).Info("mock transfer",
		"ref", req.Reference, "amount", req.Amount.Amount(), "outcome", m.s.get())
	switch m.s.get() {
	case OutcomeFailure:
		return TransferResult{ProviderRef: "mocktr_" + req.Reference, Status: "failed",
			FailReason: "mock: scripted failure"}, nil
	case OutcomePending:
		return TransferResult{ProviderRef: "mocktr_" + req.Reference, Status: "processing"}, nil
	default:
		return TransferResult{ProviderRef: "mocktr_" + req.Reference, Status: "completed",
			ReceiptURL: "https://mock.pay/receipt/" + req.Reference}, nil
	}
}

func (m *MockPayment) VerifyTransfer(ctx context.Context, providerRef string) (TransferResult, error) {
	logging.FromContext(ctx, m.log).Info("mock verify-transfer", "ref", providerRef, "outcome", m.s.get())
	if m.s.get() == OutcomeFailure {
		return TransferResult{ProviderRef: providerRef, Status: "failed", FailReason: "mock: scripted failure"}, nil
	}
	return TransferResult{ProviderRef: providerRef, Status: "completed"}, nil
}

// --- mock AIProvider (RFC-002; was MockVision) ---

// MockAI is the scriptable mock for the AI seam. By default ExtractMenu returns two deterministic
// dishes as RAW JSON in the exact schema AIService validates — so dev + CI run keyless, no network,
// and the AI-Snap flow produces the same two dishes it always has. A test can script the raw JSON
// (ScriptExtractJSON) to exercise AIService's validation + retry, or an error (ScriptExtractError) to
// exercise the transport-failure path. Scripting is one-shot-then-sticky: the scripted value is
// returned until overwritten, matching MockPayment's style.
type MockAI struct {
	log        *slog.Logger
	scriptJSON json.RawMessage
	scriptErr  error
	scriptSet  bool
}

func NewMockAI(log *slog.Logger) *MockAI { return &MockAI{log: log} }
func (m *MockAI) Name() string           { return "mock" }

// ScriptExtractJSON forces the next ExtractMenu calls to return this raw JSON (and no error). For
// tests of AIService validation/retry.
func (m *MockAI) ScriptExtractJSON(raw json.RawMessage) {
	m.scriptJSON = raw
	m.scriptErr = nil
	m.scriptSet = true
}

// ScriptExtractError forces the next ExtractMenu calls to fail with this error (transport path).
func (m *MockAI) ScriptExtractError(err error) {
	m.scriptErr = err
	m.scriptJSON = nil
	m.scriptSet = true
}

func (m *MockAI) ExtractMenu(ctx context.Context, req MenuExtractRequest) (AIRawResult, error) {
	logging.FromContext(ctx, m.log).Info("mock ai extract", "image", mask(req.ImageURL))
	if m.scriptSet {
		if m.scriptErr != nil {
			return AIRawResult{}, m.scriptErr
		}
		return AIRawResult{JSON: m.scriptJSON, Model: "mock"}, nil
	}
	// Default deterministic output, in the schema AIService validates (dishes[] with name/priceMinor/
	// confidence; prices are int64 minor units — no floats).
	raw := json.RawMessage(`{"dishes":[` +
		`{"name":"Jollof Rice","priceMinor":350000,"confidence":0.94},` +
		`{"name":"Peppersoup","priceMinor":500000,"confidence":0.88}` +
		`]}`)
	return AIRawResult{JSON: raw, Model: "mock", InputToks: 0, OutputToks: 0}, nil
}

// mask hides the middle of an address for logs (no PII, RFC §4d.iv).
func mask(s string) string {
	if len(s) <= 4 {
		return "****"
	}
	return s[:2] + "****" + s[len(s)-2:]
}

// --- mock BlobStorage (FLAG-14) ---

// MockStorage returns a deterministic-shaped local upload target so the whole upload → AI-Snap flow
// is exercisable with no cloud account. The UploadURL and PublicURL both point at a mock host; the
// frontend's dev mock-upload surface (or a test) can treat the PUT as a no-op and hand the PublicURL
// straight to CreateJob. A real impl (S3/R2/GCS) swaps in behind the same interface via config.
type MockStorage struct {
	log  *slog.Logger
	base string // public base URL the object is "served" from; defaults to https://mock.blob

	mu      sync.Mutex
	objects map[string][]byte // server-side PutObject bytes, so a test can read them back
}

func NewMockStorage(log *slog.Logger) *MockStorage {
	return &MockStorage{log: log, base: "https://mock.blob", objects: map[string][]byte{}}
}
func (m *MockStorage) Name() string { return "mock" }

// PutObject keeps the bytes in memory under `ref` so the flow is exercisable keyless; a test can
// retrieve them via GetObjectBytes.
func (m *MockStorage) PutObject(ctx context.Context, ref, contentType string, body []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.objects == nil {
		m.objects = map[string][]byte{}
	}
	cp := make([]byte, len(body))
	copy(cp, body)
	m.objects[ref] = cp
	logging.FromContext(ctx, m.log).Info("mock storage put", "key", ref, "contentType", contentType, "bytes", len(body))
	return nil
}

// PresignDownload returns a deterministic fake GET URL (the dev mock-download surface / a test treats
// it as readable).
func (m *MockStorage) PresignDownload(_ context.Context, ref string, _ time.Duration) (string, error) {
	return m.base + "/download/" + ref, nil
}

// GetObjectBytes returns bytes stored by PutObject (test helper; not part of BlobStorage).
func (m *MockStorage) GetObjectBytes(ref string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[ref]
	return b, ok
}

func (m *MockStorage) PresignUpload(ctx context.Context, req UploadRequest) (UploadTarget, error) {
	kind := req.Kind
	if kind == "" {
		kind = "upload"
	}
	ext := strings.TrimPrefix(req.Ext, ".")
	if ext == "" {
		ext = "bin"
	}
	biz := req.BusinessID
	if biz == "" {
		biz = "anon"
	}
	// object key: <kind>/<business>/<random>.<ext> — tenant-scoped so keys never collide.
	key := fmt.Sprintf("%s/%s/%s.%s", kind, biz, randHex(12), ext)
	public := m.base + "/" + key
	logging.FromContext(ctx, m.log).Info("mock storage presign", "key", key, "contentType", req.ContentType)
	return UploadTarget{
		UploadURL: m.base + "/upload/" + key,
		Method:    "PUT",
		Headers:   map[string]string{"Content-Type": req.ContentType},
		ObjectRef: key,
		PublicURL: public,
		ExpiresIn: 900,
	}, nil
}

// randHex returns n bytes of random hex (2n chars). Used for unguessable object keys.
func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

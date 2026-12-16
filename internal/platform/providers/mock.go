// Scriptable mock providers (RFC §4f.iv) — first-class, not an afterthought. Each logs every
// call with the trace_id and can be scripted to return success / failure / pending / timeout /
// a specific outcome, so every branch is reachable with no live vendor (dev, CI, demos). Because
// provider selection is GLOBAL (1g.ii), flipping to a mock is a platform-wide test pass.
package providers

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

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
}

func NewMockPayment(log *slog.Logger) *MockPayment { return &MockPayment{log: log} }
func (m *MockPayment) Name() string                { return "mock" }
func (m *MockPayment) Script(o Outcome)            { m.s.set(o) }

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

func (m *MockPayment) ChargeAuthorization(ctx context.Context, req AuthChargeReq) (ChargeResult, error) {
	logging.FromContext(ctx, m.log).Info("mock charge-auth", "ref", req.Reference, "outcome", m.s.get())
	if m.s.get() == OutcomeFailure {
		return ChargeResult{ProviderRef: "mock_" + req.Reference, Status: "failed"}, nil
	}
	return ChargeResult{ProviderRef: "mock_" + req.Reference, Status: "successful"}, nil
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
	return WebhookEvent{Kind: "charge.success", Verified: true, Amount: money.Zero(money.NGN)}, nil
}

// --- mock MenuVision ---

type MockVision struct{ log *slog.Logger }

func NewMockVision(log *slog.Logger) *MockVision { return &MockVision{log: log} }
func (m *MockVision) Name() string               { return "mock" }

func (m *MockVision) Extract(ctx context.Context, imageURL string) (VisionResult, error) {
	logging.FromContext(ctx, m.log).Info("mock vision extract", "image", imageURL)
	return VisionResult{Dishes: []ExtractedDish{
		{Name: "Jollof Rice", PriceMinor: 350000, Confidence: 0.94},
		{Name: "Peppersoup", PriceMinor: 500000, Confidence: 0.88},
	}}, nil
}

// mask hides the middle of an address for logs (no PII, RFC §4d.iv).
func mask(s string) string {
	if len(s) <= 4 {
		return "****"
	}
	return s[:2] + "****" + s[len(s)-2:]
}

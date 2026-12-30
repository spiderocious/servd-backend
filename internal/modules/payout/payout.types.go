package payout

import (
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// Payout statuses (RFC §6h). requested → approved → processing → completed, with rejected/failed as
// terminal failure branches.
const (
	StatusRequested  = "requested"
	StatusApproved   = "approved"
	StatusProcessing = "processing"
	StatusCompleted  = "completed"
	StatusFailed     = "failed"
	StatusRejected   = "rejected"
)

// --- wire requests ---

// AddAccountReq starts adding a payout bank account. The server re-runs the name-enquiry itself (never
// trusting a client-supplied name), then emails the owner a code; the account is only saved once that
// code is confirmed (ConfirmAccountReq). An account must be verified before it can receive a payout.
type AddAccountReq struct {
	BankCode      string `json:"bankCode"`
	AccountNumber string `json:"accountNumber"`
	MakeDefault   bool   `json:"makeDefault"`
}

// ConfirmAccountReq completes step 2 of adding a payout account.
type ConfirmAccountReq struct {
	ChallengeID string `json:"challengeId"`
	Code        string `json:"code"`
}

// ResendAccountReq re-sends the step-2 code for a pending account.
type ResendAccountReq struct {
	ChallengeID string `json:"challengeId"`
}

// AddAccountChallengeView is the step-1 result: nothing is saved yet, a code was emailed.
type AddAccountChallengeView struct {
	ChallengeID string `json:"challengeId"`
	Email       string `json:"email"`       // masked, e.g. "f***@gmail.com"
	AccountName string `json:"accountName"` // the provider-resolved holder name, shown on the code step
	ExpiresIn   int    `json:"expiresIn"`   // seconds
}

// ResolveReq is a standalone name-enquiry (shown live as the owner types an account number).
type ResolveReq struct {
	BankCode      string `json:"bankCode"`
	AccountNumber string `json:"accountNumber"`
}

// RequestReq asks for a payout of a given amount to a payout account (RFC §6h — request, then a
// manager approves before it executes).
type RequestReq struct {
	AccountID   string `json:"accountId"`
	AmountMinor int64  `json:"amountMinor"`
	// Note is an optional free-text label the requester adds ("Weekly payout"), shown on the payout.
	Note string `json:"note"`
	// RequestedBy is the user asking (set by the controller from the principal; nil = the system, e.g. an
	// automatic payout). Never read from the request body.
	RequestedBy *uuid.UUID `json:"-"`
}

// RejectReq carries an optional reason when a manager rejects a payout.
type RejectReq struct {
	Reason string `json:"reason"`
}

// --- wire responses ---

// AccountView is a payout account; the account number is masked (RFC §6h — API masks it).
type AccountView struct {
	ID            string `json:"id"`
	BankCode      string `json:"bankCode"`
	AccountNumber string `json:"accountNumber"` // masked
	AccountName   string `json:"accountName"`
	Verified      bool   `json:"verified"`
	IsDefault     bool   `json:"isDefault"`
	CreatedAt     string `json:"createdAt"`
	// ReadyAt is when a newly added account can first receive a payout; null once it is usable.
	ReadyAt *string `json:"readyAt"`
}

// NameView is a name-enquiry result.
type NameView struct {
	AccountName string `json:"accountName"`
	Resolved    bool   `json:"resolved"`
}

// PayoutView is one payout.
type PayoutView struct {
	ID        string  `json:"id"`
	Reference string  `json:"reference"` // "PO-1042"
	Note      *string `json:"note"`
	// RequestedBy is who asked; null for an automatic payout (the UI reads "Automatic").
	RequestedBy *RequesterView `json:"requestedBy"`
	AccountID   *string        `json:"accountId"`
	Amount      money.Money    `json:"amount"`
	Status      string         `json:"status"`
	ProviderRef *string        `json:"providerRef"`
	ReceiptPdf  *string        `json:"receiptPdf"`
	Reason      *string        `json:"failureReason"`
	CreatedAt   string         `json:"createdAt"`
	CompletedAt *string        `json:"completedAt"`
}

// RequesterView names the user behind a payout request.
type RequesterView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// BalanceView is the available-to-pay-out balance (RFC §6d.iv).
type BalanceView struct {
	Available money.Money `json:"available"`
}

// BankView is one entry of the name-enquiry bank list (GET /ref/banks).
type BankView struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// --- mappers ---

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }
func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

// maskAccount shows only the last 4 digits (RFC §6h — API masks the stored number).
func maskAccount(n string) string {
	if len(n) <= 4 {
		return "****"
	}
	return "******" + n[len(n)-4:]
}

func toAccountView(a db.PayoutAccount) AccountView {
	var readyAt *string
	if a.UsableFrom.After(time.Now()) {
		r := iso(a.UsableFrom)
		readyAt = &r
	}
	return AccountView{
		ReadyAt:       readyAt,
		ID:            a.ID.String(),
		BankCode:      a.BankCode,
		AccountNumber: maskAccount(a.AccountNumber),
		AccountName:   a.AccountName,
		Verified:      a.Verified,
		IsDefault:     a.IsDefault,
		CreatedAt:     iso(a.CreatedAt),
	}
}

func toPayoutView(p db.Payout) PayoutView {
	v := PayoutView{
		ID:          p.ID.String(),
		Reference:   p.Reference,
		Note:        p.Note,
		Amount:      money.New(p.AmountMinor, money.Currency(p.Currency)),
		Status:      p.Status,
		ProviderRef: p.ProviderRef,
		ReceiptPdf:  p.ReceiptPdf,
		Reason:      p.FailureReason,
		CreatedAt:   iso(p.CreatedAt),
		CompletedAt: isoPtr(p.CompletedAt),
	}
	if p.PayoutAccountID.Valid {
		s := uuid.UUID(p.PayoutAccountID.Bytes).String()
		v.AccountID = &s
	}
	if p.RequestedBy.Valid {
		v.RequestedBy = &RequesterView{ID: uuid.UUID(p.RequestedBy.Bytes).String()}
	}
	return v
}

// SetPinReq sets or changes the payout PIN. Changing an existing PIN is authorised by a pinref (purpose
// payout.pin-change) at the route, so the body carries only the new PIN.
type SetPinReq struct {
	NewPin string `json:"newPin"`
}

// VerifyPinReq is the single place a PIN is sent: it is exchanged for a short-lived reference for one purpose.
type VerifyPinReq struct {
	Pin     string `json:"pin"`
	Purpose string `json:"purpose"`
}

// PinRefView is the reference a successful verify returns.
type PinRefView struct {
	PinRef           string `json:"pinRef"`
	ExpiresInSeconds int    `json:"expiresInSeconds"`
}

// PinView is the PIN's status — never the PIN itself.
type PinView struct {
	IsSet     bool    `json:"isSet"`
	ChangedAt *string `json:"changedAt"`
}

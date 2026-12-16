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

// AddAccountReq registers a payout bank account; the server runs a name-enquiry and stores the
// resolved name. An account must be verified before it can receive a payout.
type AddAccountReq struct {
	BankCode      string `json:"bankCode"`
	AccountNumber string `json:"accountNumber"`
	MakeDefault   bool   `json:"makeDefault"`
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
}

// NameView is a name-enquiry result.
type NameView struct {
	AccountName string `json:"accountName"`
	Resolved    bool   `json:"resolved"`
}

// PayoutView is one payout.
type PayoutView struct {
	ID          string      `json:"id"`
	AccountID   *string     `json:"accountId"`
	Amount      money.Money `json:"amount"`
	Status      string      `json:"status"`
	ProviderRef *string     `json:"providerRef"`
	ReceiptPdf  *string     `json:"receiptPdf"`
	Reason      *string     `json:"failureReason"`
	CreatedAt   string      `json:"createdAt"`
	CompletedAt *string     `json:"completedAt"`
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
	return AccountView{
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
	return v
}

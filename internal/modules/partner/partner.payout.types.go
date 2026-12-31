package partner

import (
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// bankNames maps the common NIP bank codes to a display name for payout destinations. Unknown codes
// fall back to the code itself (still unambiguous). Extend as more banks appear in payout accounts.
var bankNames = map[string]string{
	"044":    "Access Bank",
	"050":    "Ecobank",
	"058":    "GTBank",
	"070":    "Fidelity",
	"011":    "First Bank",
	"214":    "FCMB",
	"221":    "Stanbic IBTC",
	"232":    "Sterling",
	"032":    "Union Bank",
	"033":    "UBA",
	"035":    "Wema",
	"057":    "Zenith",
	"215":    "Unity Bank",
	"076":    "Polaris",
	"082":    "Keystone",
	"999991": "PalmPay",
	"999992": "OPay",
	"50211":  "Kuda",
	"090267": "Kuda",
}

func bankLabel(code string) string {
	if n, ok := bankNames[code]; ok {
		return n
	}
	return code
}

// --- payout wire requests ---

type AddAccountReq struct {
	BankCode      string `json:"bankCode"`
	AccountNumber string `json:"accountNumber"`
}

type ResolveAccountReq struct {
	BankCode      string `json:"bankCode"`
	AccountNumber string `json:"accountNumber"`
}

type RequestPayoutReq struct {
	AmountMinor int64  `json:"amountMinor"`
	AccountID   string `json:"accountId"` // optional; defaults to the default account
	Pin         string `json:"pin"`       // 4-digit payout PIN
}

type SetPinReq struct {
	NewPin string `json:"newPin"`
}

// --- payout wire views ---

type AccountView struct {
	ID            string    `json:"id"`
	BankCode      string    `json:"bankCode"`
	AccountMasked string    `json:"accountMasked"`
	AccountName   string    `json:"accountName"`
	Verified      bool      `json:"verified"`
	IsDefault     bool      `json:"isDefault"`
	AddedAt       time.Time `json:"addedAt"`
}

type PayoutView struct {
	ID        string      `json:"id"`
	Reference string      `json:"reference"`
	Amount    money.Money `json:"amount"`
	Status    string      `json:"status"`
	ToAccount string      `json:"toAccount"`
	EarnedIn  string      `json:"earnedIn"`
	CreatedAt time.Time   `json:"createdAt"`
}

type PayoutBalanceView struct {
	Available money.Money `json:"available"`
}

type PinView struct {
	HasPin    bool       `json:"hasPin"`
	ChangedAt *time.Time `json:"changedAt,omitempty"`
}

type ResolvedAccountView struct {
	AccountName string `json:"accountName"`
}

// --- mappers ---

func maskAccount(n string) string {
	if len(n) <= 4 {
		return n
	}
	return "••••" + n[len(n)-4:]
}

func accountToView(a db.PartnerPayoutAccount) AccountView {
	return AccountView{
		ID:            a.ID.String(),
		BankCode:      a.BankCode,
		AccountMasked: maskAccount(a.AccountNumber),
		AccountName:   a.AccountName,
		Verified:      a.Verified,
		IsDefault:     a.IsDefault,
		AddedAt:       a.CreatedAt,
	}
}

// payoutReference builds a stable display reference from a payout id — "PO-" + first 4 hex, upper.
func payoutReference(id uuid.UUID) string {
	return "PO-" + strings.ToUpper(id.String()[:4])
}

// earnedInLabel: the month a payout's earnings relate to. Earnings for a month become available on the
// 1st of the next month, so a payout created in month M covers month M-1.
func earnedInLabel(createdAt time.Time) string {
	return createdAt.AddDate(0, -1, 0).Format("January 2006")
}

// payoutRowToView maps a history row (with its destination account joined) to the wire view.
func payoutRowToView(r db.ListPartnerPayoutsRow, cur money.Currency) PayoutView {
	to := ""
	if r.AccountNumber != "" {
		to = bankLabel(r.AccountBankCode) + " " + maskAccount(r.AccountNumber)
	}
	return PayoutView{
		ID:        r.ID.String(),
		Reference: payoutReference(r.ID),
		Amount:    money.New(r.AmountMinor, cur),
		Status:    r.Status,
		ToAccount: to,
		EarnedIn:  earnedInLabel(r.CreatedAt),
		CreatedAt: r.CreatedAt,
	}
}

// payoutToView maps a freshly-created payout (no account join handy) to the wire view. The account
// label is filled on the next history read.
func payoutToView(p db.PartnerPayout, cur money.Currency) PayoutView {
	return PayoutView{
		ID:        p.ID.String(),
		Reference: payoutReference(p.ID),
		Amount:    money.New(p.AmountMinor, cur),
		Status:    p.Status,
		EarnedIn:  earnedInLabel(p.CreatedAt),
		CreatedAt: p.CreatedAt,
	}
}

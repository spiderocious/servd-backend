package wallet

import (
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// ===== wire requests =====

// TopUpReq funds a wallet from the named platform_funding wallet (admin money ops, sprint 015 §9c).
type TopUpReq struct {
	AccountNo   string `json:"accountNo"`   // the target wallet's servd_account_number
	AmountMinor int64  `json:"amountMinor"` // minor units to add
	Reason      string `json:"reason"`      // audited
}

// FreezeReq toggles a wallet's status (admin). Frozen=true freezes, false unfreezes.
type FreezeReq struct {
	Frozen bool `json:"frozen"`
}

// SetAutoPayoutReq toggles/configures a restaurant's automatic payouts (owner Finance, sprint 015 §6/§8a).
// It writes scheme.auto_payout on the business `available` wallet; the worker's runAutoPayouts loop reads
// it. accountId is the default payout account the daily sweep sends to; time is "HH:MM" restaurant-local.
type SetAutoPayoutReq struct {
	Enabled        bool   `json:"enabled"`
	AccountID      string `json:"accountId"`
	MinAmountMinor int64  `json:"minAmountMinor"`
	Time           string `json:"time"`
	// Frequency: "daily" (default) | "weekdays" | "weekly"; Weekday 0=Sun…6=Sat for weekly. Times are Lagos time.
	Frequency string `json:"frequency"`
	Weekday   int    `json:"weekday"`
}

// ===== wire responses =====

// WalletView is one wallet with its spendable balance (admin + owner).
type WalletView struct {
	ID        string      `json:"id"`
	AccountNo string      `json:"accountNo"`
	OwnerType string      `json:"ownerType"`
	OwnerID   *string     `json:"ownerId"`
	Kind      string      `json:"kind"`
	Type      string      `json:"type"`
	Balance   money.Money `json:"balance"`
	Status    string      `json:"status"`
	Band      string      `json:"band"`
	CreatedAt string      `json:"createdAt"`
}

// PlatformOverview is the admin money dashboard (sprint 015 §9a): Servd's own wallets.
type PlatformOverview struct {
	Wallets []WalletView `json:"wallets"`
}

// OwnerWalletsView is the owner Finance read: the restaurant's available + pending (+ cash) wallets,
// with the two headline balances surfaced for the Finance tiles.
type OwnerWalletsView struct {
	Available money.Money  `json:"available"`
	Pending   money.Money  `json:"pending"`
	Wallets   []WalletView `json:"wallets"`
}

// FeedEntry is one movement that touched a wallet (the admin wallet-detail history).
type FeedEntry struct {
	LineID      string      `json:"lineId"`
	JournalID   string      `json:"journalId"`
	JournalKind string      `json:"journalKind"`
	Direction   string      `json:"direction"`
	Amount      money.Money `json:"amount"`
	Memo        *string     `json:"memo"`
	OrderID     *string     `json:"orderId"`
	PaymentID   *string     `json:"paymentId"`
	CreatedAt   string      `json:"createdAt"`
}

// WalletDetailView is a wallet + its recent feed (the admin wallet-detail screen).
type WalletDetailView struct {
	Wallet WalletView  `json:"wallet"`
	Feed   []FeedEntry `json:"feed"`
}

// AutoPayoutView is the owner's current automatic-payout setting (GET), read from the business
// `available` wallet's scheme. Enabled=false with empty fields when never configured.
type AutoPayoutView struct {
	Enabled        bool   `json:"enabled"`
	AccountID      string `json:"accountId"`
	MinAmountMinor int64  `json:"minAmountMinor"`
	Time           string `json:"time"`
	Frequency      string `json:"frequency"`
	Weekday        int    `json:"weekday"`
}

func autoPayoutView(ap AutoPayout) AutoPayoutView {
	ap.NormaliseSchedule()
	return AutoPayoutView{
		Enabled: ap.Enabled, AccountID: ap.AccountID, MinAmountMinor: ap.MinAmountMinor, Time: ap.Time,
		Frequency: ap.Frequency, Weekday: ap.Weekday,
	}
}

// ===== mappers =====

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func toWalletView(w db.Wallet, bal money.Money) WalletView {
	v := WalletView{
		ID:        w.ID.String(),
		AccountNo: w.ServdAccountNo,
		OwnerType: w.OwnerType,
		Kind:      w.Kind,
		Type:      w.Type,
		Balance:   bal,
		Status:    w.Status,
		Band:      Band(w.ServdAccountNo),
		CreatedAt: iso(w.CreatedAt),
	}
	if w.OwnerID.Valid {
		s := uuid.UUID(w.OwnerID.Bytes).String()
		v.OwnerID = &s
	}
	return v
}

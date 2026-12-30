package wallet

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Wallet module codes (sprint 015). SV-WALLET-… namespace. Admin money views + owner wallet reads +
// the admin top-up / freeze. Each branch carries a distinct identity, separate from its HTTP status.
var (
	// success
	CodePlatformOverview = codes.New("SV-WALLET-OK-0001", "wallet.platform_overview", codes.SevOK, http.StatusOK)
	CodeWalletDetail     = codes.New("SV-WALLET-OK-0002", "wallet.detail", codes.SevOK, http.StatusOK)
	CodeWalletFeed       = codes.New("SV-WALLET-OK-0003", "wallet.feed", codes.SevOK, http.StatusOK)
	CodeToppedUp         = codes.New("SV-WALLET-OK-0004", "wallet.topped_up", codes.SevOK, http.StatusOK)
	CodeFrozen           = codes.New("SV-WALLET-OK-0005", "wallet.frozen", codes.SevOK, http.StatusOK)
	CodeUnfrozen         = codes.New("SV-WALLET-OK-0006", "wallet.unfrozen", codes.SevOK, http.StatusOK)
	CodeOwnerWallets     = codes.New("SV-WALLET-OK-0007", "wallet.owner_wallets", codes.SevOK, http.StatusOK)
	CodeAutoPayout       = codes.New("SV-WALLET-OK-0008", "wallet.auto_payout", codes.SevOK, http.StatusOK)
	CodeAutoPayoutSet    = codes.New("SV-WALLET-OK-0009", "wallet.auto_payout_set", codes.SevOK, http.StatusOK)

	// validation
	CodeValidation   = codes.New("SV-WALLET-ERR-0001", "wallet.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadAccountNo = codes.New("SV-WALLET-ERR-0002", "wallet.bad_account_number", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadAmount    = codes.New("SV-WALLET-ERR-0003", "wallet.bad_amount", codes.SevBodyValidation, http.StatusUnprocessableEntity)

	// not found
	CodeWalletNotFound = codes.New("SV-WALLET-ERR-0010", "wallet.not_found", codes.SevNotFound, http.StatusNotFound)

	// business-rule
	CodeWalletFrozenErr = codes.New("SV-WALLET-ERR-0020", "wallet.frozen_rejected", codes.SevConflict, http.StatusConflict)

	// persistence
	CodePersist = codes.New("SV-WALLET-ERR-0040", "wallet.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"wallet.platform_overview":  "Platform wallet overview.",
		"wallet.detail":             "Wallet detail.",
		"wallet.feed":               "Wallet history.",
		"wallet.topped_up":          "Wallet topped up.",
		"wallet.frozen":             "Wallet frozen.",
		"wallet.unfrozen":           "Wallet unfrozen.",
		"wallet.owner_wallets":      "Your wallets.",
		"wallet.auto_payout":        "Automatic payout settings.",
		"wallet.auto_payout_set":    "Automatic payouts updated.",
		"wallet.validation":         "Some details need another look.",
		"wallet.bad_account_number": "That account number isn't valid.",
		"wallet.bad_amount":         "Enter a valid amount.",
		"wallet.not_found":          "We couldn't find that wallet.",
		"wallet.frozen_rejected":    "That wallet is frozen.",
		"wallet.persist":            "Something went wrong on our end.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

// requiredMessageKeys lists every message key this module resolves, asserted present at boot.
func requiredMessageKeys() []string {
	return []string{
		"wallet.platform_overview", "wallet.detail", "wallet.feed", "wallet.topped_up",
		"wallet.frozen", "wallet.unfrozen", "wallet.owner_wallets",
		"wallet.auto_payout", "wallet.auto_payout_set", "wallet.validation",
		"wallet.bad_account_number", "wallet.bad_amount", "wallet.not_found",
		"wallet.frozen_rejected", "wallet.persist",
	}
}

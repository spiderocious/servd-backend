package partner

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Partner payout codes (sprint 019 F2). SV-PTNR-PO-… namespace.
var (
	CodePayoutAccounts     = codes.New("SV-PTNR-PO-OK-0001", "partner.payout.accounts", codes.SevOK, http.StatusOK)
	CodePayoutAccountAdded = codes.New("SV-PTNR-PO-OK-0002", "partner.payout.account_added", codes.SevOK, http.StatusCreated)
	CodePayoutDefaultSet   = codes.New("SV-PTNR-PO-OK-0003", "partner.payout.default_set", codes.SevOK, http.StatusOK)
	CodePayoutResolved     = codes.New("SV-PTNR-PO-OK-0004", "partner.payout.resolved", codes.SevOK, http.StatusOK)
	CodePayoutBalance      = codes.New("SV-PTNR-PO-OK-0005", "partner.payout.balance", codes.SevOK, http.StatusOK)
	CodePayoutList         = codes.New("SV-PTNR-PO-OK-0006", "partner.payout.list", codes.SevOK, http.StatusOK)
	CodePayoutRequested    = codes.New("SV-PTNR-PO-OK-0007", "partner.payout.requested", codes.SevOK, http.StatusOK)
	CodePayoutPinStatus    = codes.New("SV-PTNR-PO-OK-0008", "partner.payout.pin_status", codes.SevOK, http.StatusOK)
	CodePayoutPinSaved     = codes.New("SV-PTNR-PO-OK-0009", "partner.payout.pin_saved", codes.SevOK, http.StatusOK)
	CodePayoutAutoGet      = codes.New("SV-PTNR-PO-OK-0010", "partner.payout.auto_get", codes.SevOK, http.StatusOK)
	CodePayoutAutoSet      = codes.New("SV-PTNR-PO-OK-0011", "partner.payout.auto_set", codes.SevOK, http.StatusOK)

	CodePayoutValidation      = codes.New("SV-PTNR-PO-ERR-0001", "partner.payout.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodePayoutResolveFailed   = codes.New("SV-PTNR-PO-ERR-0002", "partner.payout.resolve_failed", codes.SevBusinessRule, http.StatusUnprocessableEntity)
	CodePayoutAccountNotFound = codes.New("SV-PTNR-PO-ERR-0003", "partner.payout.account_not_found", codes.SevNotFound, http.StatusNotFound)
	CodePayoutInsufficient    = codes.New("SV-PTNR-PO-ERR-0004", "partner.payout.insufficient", codes.SevBusinessRule, http.StatusUnprocessableEntity)
	CodePayoutPinInvalid      = codes.New("SV-PTNR-PO-ERR-0005", "partner.payout.pin_invalid", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodePayoutPinWrong        = codes.New("SV-PTNR-PO-ERR-0006", "partner.payout.pin_wrong", codes.SevForbidden, http.StatusForbidden)
	CodePayoutTransferFailed  = codes.New("SV-PTNR-PO-ERR-0007", "partner.payout.transfer_failed", codes.SevUpstream, http.StatusBadGateway)
)

func registerPayoutMessages() {
	for k, v := range map[string]string{
		"partner.payout.accounts":          "OK",
		"partner.payout.account_added":     "Account added.",
		"partner.payout.default_set":       "Default account updated.",
		"partner.payout.resolved":          "OK",
		"partner.payout.balance":           "OK",
		"partner.payout.list":              "OK",
		"partner.payout.requested":         "Payout on its way.",
		"partner.payout.pin_status":        "OK",
		"partner.payout.pin_saved":         "PIN saved.",
		"partner.payout.auto_get":          "OK",
		"partner.payout.auto_set":          "Automatic payouts updated.",
		"partner.payout.validation":        "Some fields need attention.",
		"partner.payout.resolve_failed":    "We couldn't verify that account. Check the bank and number.",
		"partner.payout.account_not_found": "We couldn't find that payout account.",
		"partner.payout.insufficient":      "That's more than your available balance.",
		"partner.payout.pin_invalid":       "Your PIN must be 4 digits.",
		"partner.payout.pin_wrong":         "That PIN isn't right.",
		"partner.payout.transfer_failed":   "The transfer didn't go through. Your balance is unchanged.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredPayoutMessageKeys() []string {
	return []string{
		"partner.payout.accounts", "partner.payout.account_added", "partner.payout.default_set",
		"partner.payout.resolved", "partner.payout.balance", "partner.payout.list", "partner.payout.requested",
		"partner.payout.pin_status", "partner.payout.pin_saved", "partner.payout.auto_get",
		"partner.payout.auto_set", "partner.payout.validation",
		"partner.payout.resolve_failed", "partner.payout.account_not_found", "partner.payout.insufficient",
		"partner.payout.pin_invalid", "partner.payout.pin_wrong", "partner.payout.transfer_failed",
	}
}

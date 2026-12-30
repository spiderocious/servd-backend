package payout

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Payout module codes (RFC §6h). SV-PO-… namespace. Each branch of account management, name-enquiry,
// request/approve/reject, execution, and the bank list carries a distinct identity, separate from
// its HTTP status.
var (
	// success
	CodePinVerified     = codes.New("SV-PO-OK-0015", "payout.pin_verified", codes.SevOK, http.StatusOK)
	CodePinSaved        = codes.New("SV-PO-OK-0013", "payout.pin_saved", codes.SevOK, http.StatusOK)
	CodePinStatus       = codes.New("SV-PO-OK-0014", "payout.pin_status", codes.SevOK, http.StatusOK)
	CodeAccountAdded    = codes.New("SV-PO-OK-0001", "payout.account_added", codes.SevOK, http.StatusCreated)
	CodeAccountList     = codes.New("SV-PO-OK-0002", "payout.account_list", codes.SevOK, http.StatusOK)
	CodeAccountDefault  = codes.New("SV-PO-OK-0003", "payout.account_default_set", codes.SevOK, http.StatusOK)
	CodeNameResolved    = codes.New("SV-PO-OK-0004", "payout.name_resolved", codes.SevOK, http.StatusOK)
	CodePayoutRequested = codes.New("SV-PO-OK-0005", "payout.requested", codes.SevOK, http.StatusCreated)
	CodePayoutApproved  = codes.New("SV-PO-OK-0006", "payout.approved", codes.SevOK, http.StatusOK)
	CodePayoutRejected  = codes.New("SV-PO-OK-0007", "payout.rejected", codes.SevOK, http.StatusOK)
	CodePayoutList      = codes.New("SV-PO-OK-0008", "payout.list", codes.SevOK, http.StatusOK)
	CodePayoutDetail    = codes.New("SV-PO-OK-0009", "payout.detail", codes.SevOK, http.StatusOK)
	CodeBankList        = codes.New("SV-PO-OK-0010", "payout.bank_list", codes.SevOK, http.StatusOK)
	CodeBalance         = codes.New("SV-PO-OK-0011", "payout.balance", codes.SevOK, http.StatusOK)
	CodeAccountOTPSent  = codes.New("SV-PO-OK-0012", "payout.account_otp_sent", codes.SevOK, http.StatusOK)

	// validation
	CodeValidation = codes.New("SV-PO-ERR-0001", "payout.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadAmount  = codes.New("SV-PO-ERR-0002", "payout.bad_amount", codes.SevBodyValidation, http.StatusUnprocessableEntity)

	// not found
	CodeAccountNotFound = codes.New("SV-PO-ERR-0010", "payout.account_not_found", codes.SevNotFound, http.StatusNotFound)
	CodePayoutNotFound  = codes.New("SV-PO-ERR-0011", "payout.not_found", codes.SevNotFound, http.StatusNotFound)

	// business-rule conflicts
	CodeUnverifiedAccount     = codes.New("SV-PO-ERR-0020", "payout.account_unverified", codes.SevConflict, http.StatusConflict)
	CodeInsufficientFunds     = codes.New("SV-PO-ERR-0021", "payout.insufficient_funds", codes.SevConflict, http.StatusConflict)
	CodeNotApprovable         = codes.New("SV-PO-ERR-0022", "payout.not_approvable", codes.SevConflict, http.StatusConflict)
	CodeNameMismatch          = codes.New("SV-PO-ERR-0023", "payout.name_unresolved", codes.SevConflict, http.StatusConflict)
	CodeAccountDuplicate      = codes.New("SV-PO-ERR-0024", "payout.account_duplicate", codes.SevConflict, http.StatusConflict)
	CodeAccountChallengeGone  = codes.New("SV-PO-ERR-0025", "payout.account_challenge_gone", codes.SevConflict, http.StatusConflict)
	CodeAccountOTPWrong       = codes.New("SV-PO-ERR-0026", "payout.account_otp_wrong", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeAccountOTPTooMany     = codes.New("SV-PO-ERR-0027", "payout.account_otp_too_many", codes.SevRateLimited, http.StatusTooManyRequests)
	CodePinInvalid            = codes.New("SV-PO-ERR-0003", "payout.pin_invalid", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodePinRequired           = codes.New("SV-PO-ERR-0032", "payout.pin_required", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodePinWrong              = codes.New("SV-PO-ERR-0031", "payout.pin_wrong", codes.SevConflict, http.StatusConflict)
	CodeManagersCannotRequest = codes.New("SV-PO-ERR-0034", "payout.managers_cannot_request", codes.SevForbidden, http.StatusForbidden)
	CodeBelowMinimum          = codes.New("SV-PO-ERR-0033", "payout.below_minimum", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeAccountCoolingDown    = codes.New("SV-PO-ERR-0029", "payout.account_cooling_down", codes.SevConflict, http.StatusConflict)
	CodeAccountOTPResend      = codes.New("SV-PO-ERR-0028", "payout.account_otp_resend_too_soon", codes.SevRateLimited, http.StatusTooManyRequests)

	// provider / persistence
	CodeProviderDown = codes.New("SV-PO-ERR-0030", "payout.provider_error", codes.SevServerFault, http.StatusBadGateway)
	CodePersist      = codes.New("SV-PO-ERR-0040", "payout.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"payout.account_added":               "Payout account added.",
		"payout.account_list":                "OK",
		"payout.account_default_set":         "Default payout account updated.",
		"payout.name_resolved":               "OK",
		"payout.requested":                   "Payout requested. It needs manager approval before it's sent.",
		"payout.approved":                    "Payout approved and queued for transfer.",
		"payout.rejected":                    "Payout rejected.",
		"payout.list":                        "OK",
		"payout.detail":                      "OK",
		"payout.bank_list":                   "OK",
		"payout.balance":                     "OK",
		"payout.account_otp_sent":            "We emailed you a code to confirm this payout account.",
		"payout.account_duplicate":           "That payout account has already been added.",
		"payout.pin_saved":                   "Payout PIN saved.",
		"payout.pin_verified":                "PIN confirmed.",
		"payout.pin_status":                  "Payout PIN status.",
		"payout.pin_invalid":                 "The PIN must be exactly 4 digits.",
		"payout.pin_wrong":                   "That current PIN is incorrect.",
		"payout.managers_cannot_request":     "The owner has turned off payout requests from managers.",
		"payout.below_minimum":               "That is below your minimum payout amount. Lower the minimum in Settings, or request a larger amount.",
		"payout.pin_required":                "Enter your payout PIN to continue.",
		"payout.account_cooling_down":        "This account was added recently. It can receive payouts 24 hours after it was added.",
		"payout.account_challenge_gone":      "This confirmation has expired. Start adding the account again.",
		"payout.account_otp_wrong":           "That code isn't right. Check it and try again.",
		"payout.account_otp_too_many":        "Too many wrong codes. Start adding the account again.",
		"payout.account_otp_resend_too_soon": "Please wait a moment before asking for another code.",
		"payout.validation":                  "Some fields need attention.",
		"payout.bad_amount":                  "The amount isn't valid.",
		"payout.account_not_found":           "We couldn't find that payout account.",
		"payout.not_found":                   "We couldn't find that payout.",
		"payout.account_unverified":          "Verify the account before paying out to it.",
		"payout.insufficient_funds":          "You don't have enough available balance for that payout.",
		"payout.not_approvable":              "That payout can't be approved — it isn't awaiting approval.",
		"payout.name_unresolved":             "We couldn't verify that account. Check the bank and number.",
		"payout.provider_error":              "The transfer provider is unavailable. Please try again.",
		"payout.persist":                     "Something went wrong with the payout.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"payout.account_added", "payout.account_list", "payout.account_default_set",
		"payout.name_resolved", "payout.requested", "payout.approved", "payout.rejected",
		"payout.list", "payout.detail", "payout.bank_list", "payout.balance",
		"payout.validation", "payout.bad_amount", "payout.account_not_found", "payout.not_found",
		"payout.account_unverified", "payout.insufficient_funds", "payout.not_approvable",
		"payout.name_unresolved", "payout.provider_error", "payout.persist",
		"payout.account_otp_sent", "payout.account_duplicate", "payout.account_challenge_gone",
		"payout.account_otp_wrong", "payout.account_otp_too_many", "payout.account_otp_resend_too_soon",
		"payout.account_cooling_down", "payout.pin_saved", "payout.pin_verified", "payout.pin_status", "payout.pin_invalid", "payout.pin_wrong", "payout.pin_required", "payout.below_minimum", "payout.managers_cannot_request",
	}
}

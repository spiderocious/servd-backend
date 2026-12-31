package partner

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Referral partner module (sprint 019 F2). SV-PTNR-… namespace. aud:partner — a separate principal
// from owners/staff/admin. Every branch carries a distinct identity, separate from its HTTP status.
var (
	// success
	CodeSignedUp     = codes.New("SV-PTNR-OK-0001", "partner.signed_up", codes.SevOK, http.StatusCreated)
	CodeOTPSent      = codes.New("SV-PTNR-OK-0002", "partner.otp_sent", codes.SevOK, http.StatusOK)
	CodeLoggedIn     = codes.New("SV-PTNR-OK-0003", "partner.logged_in", codes.SevOK, http.StatusOK)
	CodeMe           = codes.New("SV-PTNR-OK-0004", "partner.me", codes.SevOK, http.StatusOK)
	CodeDashboard    = codes.New("SV-PTNR-OK-0005", "partner.dashboard", codes.SevOK, http.StatusOK)
	CodeRestaurants  = codes.New("SV-PTNR-OK-0006", "partner.restaurants", codes.SevOK, http.StatusOK)
	CodeProfileSaved = codes.New("SV-PTNR-OK-0007", "partner.profile_saved", codes.SevOK, http.StatusOK)
	CodeConfig       = codes.New("SV-PTNR-OK-0008", "partner.config", codes.SevOK, http.StatusOK)
	CodeClosed       = codes.New("SV-PTNR-OK-0009", "partner.closed", codes.SevOK, http.StatusOK)

	// validation / auth
	CodeValidation = codes.New("SV-PTNR-ERR-0001", "partner.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeEmailTaken = codes.New("SV-PTNR-ERR-0002", "partner.email_taken", codes.SevConflict, http.StatusConflict)
	CodeNotPartner = codes.New("SV-PTNR-ERR-0003", "partner.not_a_partner", codes.SevForbidden, http.StatusForbidden)
	CodeOTPExpired = codes.New("SV-PTNR-ERR-0010", "partner.otp_expired", codes.SevAuth, http.StatusUnauthorized)
	CodeOTPWrong   = codes.New("SV-PTNR-ERR-0011", "partner.otp_wrong", codes.SevAuth, http.StatusUnauthorized)
	CodeOTPTooMany = codes.New("SV-PTNR-ERR-0012", "partner.otp_too_many", codes.SevRateLimited, http.StatusTooManyRequests)

	// not found / persist
	CodeNotFound = codes.New("SV-PTNR-ERR-0020", "partner.not_found", codes.SevNotFound, http.StatusNotFound)
	CodePersist  = codes.New("SV-PTNR-ERR-0099", "partner.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func registerMessages() {
	for k, v := range map[string]string{
		"partner.signed_up":     "Welcome to Servd. You’re now a partner.",
		"partner.otp_sent":      "We’ve sent you a code.",
		"partner.logged_in":     "OK",
		"partner.me":            "OK",
		"partner.dashboard":     "OK",
		"partner.restaurants":   "OK",
		"partner.profile_saved": "Saved.",
		"partner.config":        "OK",
		"partner.closed":        "Your partner account is closed.",
		"partner.validation":    "Some fields need attention.",
		"partner.email_taken":   "There’s already a partner with that email.",
		"partner.not_a_partner": "This account isn’t a partner account.",
		"partner.otp_expired":   "That code has expired. Ask for a new one.",
		"partner.otp_wrong":     "That code isn’t right.",
		"partner.otp_too_many":  "Too many tries. Wait a moment and ask for a new code.",
		"partner.not_found":     "We couldn’t find that.",
		"partner.persist":       "Something went wrong. Please try again.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"partner.signed_up", "partner.otp_sent", "partner.logged_in", "partner.me", "partner.dashboard",
		"partner.restaurants", "partner.profile_saved", "partner.config", "partner.closed",
		"partner.validation", "partner.email_taken", "partner.not_a_partner", "partner.otp_expired",
		"partner.otp_wrong", "partner.otp_too_many", "partner.not_found", "partner.persist",
	}
}

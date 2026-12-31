package partner

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Security + settings codes (Settings → Security / Payouts tabs: 2FA, devices, login alerts, logo,
// payout settings). SV-PTNR-SEC-* so they stand apart from the core + payout code ranges.
var (
	CodeSecurityStatus  = codes.New("SV-PTNR-SEC-0001", "partner.security_status", codes.SevOK, http.StatusOK)
	CodeTotpEnrolled    = codes.New("SV-PTNR-SEC-0002", "partner.totp_enrolled", codes.SevOK, http.StatusOK)
	CodeTotpEnabled     = codes.New("SV-PTNR-SEC-0003", "partner.totp_enabled", codes.SevOK, http.StatusOK)
	CodeTotpDisabled    = codes.New("SV-PTNR-SEC-0004", "partner.totp_disabled", codes.SevOK, http.StatusOK)
	CodeDevicesListed   = codes.New("SV-PTNR-SEC-0005", "partner.devices_listed", codes.SevOK, http.StatusOK)
	CodeDeviceSignedOut = codes.New("SV-PTNR-SEC-0006", "partner.device_signed_out", codes.SevOK, http.StatusOK)
	CodeLoginAlertsSet  = codes.New("SV-PTNR-SEC-0007", "partner.login_alerts_set", codes.SevOK, http.StatusOK)
	CodeLogoSet         = codes.New("SV-PTNR-SEC-0008", "partner.logo_set", codes.SevOK, http.StatusOK)

	CodeTotpNotEnrolling = codes.New("SV-PTNR-SEC-0101", "partner.totp_not_enrolling", codes.SevConflict, http.StatusConflict)
	CodeTotpWrong        = codes.New("SV-PTNR-SEC-0102", "partner.totp_wrong", codes.SevAuth, http.StatusUnauthorized)
	CodeTotpNotEnabled   = codes.New("SV-PTNR-SEC-0103", "partner.totp_not_enabled", codes.SevConflict, http.StatusConflict)
	CodeSecurityValidate = codes.New("SV-PTNR-SEC-0104", "partner.security_validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
)

func registerSecurityMessages() {
	for k, v := range map[string]string{
		"partner.security_status":     "OK",
		"partner.totp_enrolled":       "Scan the QR with your authenticator app, then enter a code.",
		"partner.totp_enabled":        "Two-step verification is on.",
		"partner.totp_disabled":       "Two-step verification is off.",
		"partner.devices_listed":      "OK",
		"partner.device_signed_out":   "Signed out.",
		"partner.login_alerts_set":    "Saved.",
		"partner.logo_set":            "Logo updated.",
		"partner.totp_not_enrolling":  "Start by scanning the QR code first.",
		"partner.totp_wrong":          "That code isn’t right.",
		"partner.totp_not_enabled":    "Two-step verification isn’t on.",
		"partner.security_validation": "Some fields need attention.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredSecurityMessageKeys() []string {
	return []string{
		"partner.security_status", "partner.totp_enrolled", "partner.totp_enabled", "partner.totp_disabled",
		"partner.devices_listed", "partner.device_signed_out", "partner.login_alerts_set", "partner.logo_set",
		"partner.totp_not_enrolling", "partner.totp_wrong", "partner.totp_not_enabled", "partner.security_validation",
	}
}

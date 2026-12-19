package identity

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Identity codes (RFC §4a). Distinct SV-… identities per logical branch so a reader can tell
// exactly which path ran from the code alone.
//
// Numbering: the platform `codes` package owns the generic cross-cutting auth outcomes in the
// SV-AUTH-ERR-0001..0099 band (Unauthorized etc.). This module's own error branches therefore
// start at SV-AUTH-ERR-0100, so a module code can never collide with a shared one at boot.
var (
	// success — the identity module owns the whole SV-AUTH-OK space.
	CodeSignedUp   = codes.New("SV-AUTH-OK-0001", "auth.signed_up", codes.SevOK, http.StatusCreated)
	CodeOTPSent    = codes.New("SV-AUTH-OK-0002", "auth.otp_sent", codes.SevOK, http.StatusOK)
	CodeLoggedIn   = codes.New("SV-AUTH-OK-0003", "auth.logged_in", codes.SevOK, http.StatusOK)
	CodeRefreshed  = codes.New("SV-AUTH-OK-0004", "auth.refreshed", codes.SevOK, http.StatusOK)
	CodePinOK      = codes.New("SV-AUTH-OK-0005", "auth.pin_ok", codes.SevOK, http.StatusOK)
	CodeSignedOut  = codes.New("SV-AUTH-OK-0006", "auth.signed_out", codes.SevOK, http.StatusOK)
	CodeMe         = codes.New("SV-AUTH-OK-0007", "auth.me", codes.SevOK, http.StatusOK)
	CodeRoleSaved  = codes.New("SV-AUTH-OK-0008", "auth.role_saved", codes.SevOK, http.StatusOK)
	CodeStaffSaved = codes.New("SV-AUTH-OK-0009", "auth.staff_saved", codes.SevOK, http.StatusCreated)
	// CodeStaffList — the business's staff roster (FLAG-01).
	CodeStaffList = codes.New("SV-AUTH-OK-0010", "auth.staff_list", codes.SevOK, http.StatusOK)
	// CodeChallengeIssued — a login/signup intent initiated a credential step (auth-method
	// negotiation). Carries a ChallengeView {challenge, channel, expiresIn}. Returned identically for a
	// known or unknown login email (no enumeration) — only whether an email actually went out differs.
	CodeChallengeIssued = codes.New("SV-AUTH-OK-0011", "auth.challenge_issued", codes.SevOK, http.StatusOK)
	// CodeStaffUpdated — a staff member's role/home-branch/name/phone was changed (GAP 12,
	// PATCH /owner/staff/:id). 200, distinct from CodeStaffSaved (201 on create).
	CodeStaffUpdated = codes.New("SV-AUTH-OK-0012", "auth.staff_updated", codes.SevOK, http.StatusOK)
	// CodeStaffRemoved — a staff member was hard-deleted (#7, DELETE /owner/staff/:id). 200.
	CodeStaffRemoved = codes.New("SV-AUTH-OK-0013", "auth.staff_removed", codes.SevOK, http.StatusOK)

	// failures — each a distinct branch; module band starts at 0100.
	CodeOTPResendTooSoon = codes.New("SV-AUTH-ERR-0100", "auth.otp_resend_too_soon", codes.SevRateLimited, http.StatusTooManyRequests)
	CodeOTPNoChallenge   = codes.New("SV-AUTH-ERR-0101", "auth.otp_no_challenge", codes.SevAuth, http.StatusUnauthorized)
	CodeOTPWrong         = codes.New("SV-AUTH-ERR-0102", "auth.otp_wrong", codes.SevAuth, http.StatusUnauthorized)
	CodeOTPTooManyTries  = codes.New("SV-AUTH-ERR-0103", "auth.otp_too_many", codes.SevAuth, http.StatusTooManyRequests)
	CodeInvalidRefresh   = codes.New("SV-AUTH-ERR-0104", "auth.invalid_refresh", codes.SevAuth, http.StatusUnauthorized)
	CodePinWrong         = codes.New("SV-AUTH-ERR-0105", "auth.pin_wrong", codes.SevAuth, http.StatusUnauthorized)
	CodePinLocked        = codes.New("SV-AUTH-ERR-0106", "auth.pin_locked", codes.SevForbidden, http.StatusForbidden)
	CodeUserNotFound     = codes.New("SV-AUTH-ERR-0107", "auth.user_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeEmailTaken       = codes.New("SV-AUTH-ERR-0108", "auth.email_taken", codes.SevConflict, http.StatusConflict)
	CodeValidation       = codes.New("SV-AUTH-ERR-0109", "auth.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeRoleLimit        = codes.New("SV-AUTH-ERR-0110", "auth.role_limit", codes.SevBusinessRule, http.StatusConflict)
	CodeOTPSendFailed    = codes.New("SV-AUTH-ERR-0111", "auth.otp_send_failed", codes.SevUpstream, http.StatusBadGateway)
	CodePersist          = codes.New("SV-AUTH-ERR-0112", "auth.persist", codes.SevServerFault, http.StatusInternalServerError)
	// staff-create (FLAG-01) branches.
	CodeRoleNotFound     = codes.New("SV-AUTH-ERR-0113", "auth.role_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeCannotAssignOwner = codes.New("SV-AUTH-ERR-0114", "auth.cannot_assign_owner_role", codes.SevBusinessRule, http.StatusConflict)
)

func init() {
	for k, v := range map[string]string{
		"auth.signed_up":            "Your account is ready.",
		"auth.otp_sent":             "We've sent you a code.",
		"auth.logged_in":            "Welcome back.",
		"auth.refreshed":            "Session refreshed.",
		"auth.pin_ok":               "Unlocked.",
		"auth.signed_out":           "Signed out.",
		"auth.me":                   "OK",
		"auth.role_saved":           "Role saved.",
		"auth.staff_saved":          "Staff member saved.",
		"auth.staff_updated":        "Staff member updated.",
		"auth.staff_removed":        "Staff member removed.",
		"auth.staff_list":           "OK",
		"auth.challenge_issued":     "We've sent you a code.",
		"auth.role_not_found":       "We couldn't find that role.",
		"auth.cannot_assign_owner_role": "You can't assign the owner role to a staff member.",
		"auth.otp_resend_too_soon":  "Please wait a moment before requesting another code.",
		"auth.otp_no_challenge":     "That code has expired. Request a new one.",
		"auth.otp_wrong":            "That code isn't right. Try again.",
		"auth.otp_too_many":         "Too many attempts. Request a new code.",
		"auth.invalid_refresh":      "Your session has expired. Please sign in again.",
		"auth.pin_wrong":            "That PIN isn't right.",
		"auth.pin_locked":           "This device is locked. A manager must unlock it.",
		"auth.user_not_found":       "We couldn't find that account.",
		"auth.email_taken":          "An account with that email already exists.",
		"auth.validation":           "Please check the details you entered.",
		"auth.role_limit":           "You've reached your plan's limit for custom roles.",
		"auth.otp_send_failed":      "We couldn't send your code right now. Please try again.",
		"auth.persist":              "Something went wrong saving that. Please try again.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"auth.signed_up", "auth.otp_sent", "auth.logged_in", "auth.refreshed", "auth.pin_ok",
		"auth.signed_out", "auth.me", "auth.role_saved", "auth.staff_saved", "auth.staff_list",
		"auth.challenge_issued", "auth.staff_updated", "auth.staff_removed",
		"auth.otp_resend_too_soon", "auth.otp_no_challenge", "auth.otp_wrong", "auth.otp_too_many",
		"auth.invalid_refresh", "auth.pin_wrong", "auth.pin_locked", "auth.user_not_found",
		"auth.email_taken", "auth.validation", "auth.role_limit", "auth.otp_send_failed", "auth.persist",
		"auth.role_not_found", "auth.cannot_assign_owner_role",
	}
}

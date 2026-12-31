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
	// CodeAccessesListed — sprint 021 (F3): the identity's flattened access list (direct-mode login). 200.
	CodeAccessesListed = codes.New("SV-AUTH-OK-0024", "auth.accesses_listed", codes.SevOK, http.StatusOK)
	// Onboarding wizard (sprint 021 F6).
	CodeOnboardingBusinessCreated = codes.New("SV-AUTH-OK-0025", "auth.onboarding_business_created", codes.SevOK, http.StatusCreated)
	CodeOnboardingProgress        = codes.New("SV-AUTH-OK-0026", "auth.onboarding_progress", codes.SevOK, http.StatusOK)
	CodeOnboardingComplete        = codes.New("SV-AUTH-OK-0027", "auth.onboarding_complete", codes.SevOK, http.StatusOK)
	// CodeSignedUpIdentity — sprint 021 F5: identity-only signup succeeded (returns an identity token the
	// accounts app carries into the onboarding wizard). 201.
	CodeSignedUpIdentity = codes.New("SV-AUTH-OK-0028", "auth.signed_up_identity", codes.SevOK, http.StatusCreated)
	// CodeOnboardingCheckoutRequired — can't complete onboarding until the mandatory card checkout is done
	// (the F7 gate). 409.
	CodeOnboardingCheckoutRequired = codes.New("SV-AUTH-ERR-0127", "auth.onboarding_checkout_required", codes.SevBusinessRule, http.StatusConflict)
	// CodeChallengeIssued — a login/signup intent initiated a credential step (auth-method
	// negotiation). Carries a ChallengeView {challenge, channel, expiresIn}. Returned identically for a
	// known or unknown login email (no enumeration) — only whether an email actually went out differs.
	CodeChallengeIssued = codes.New("SV-AUTH-OK-0011", "auth.challenge_issued", codes.SevOK, http.StatusOK)
	// CodeStaffUpdated — a staff member's role/home-branch/name/phone was changed (GAP 12,
	// PATCH /owner/staff/:id). 200, distinct from CodeStaffSaved (201 on create).
	CodeStaffUpdated = codes.New("SV-AUTH-OK-0012", "auth.staff_updated", codes.SevOK, http.StatusOK)
	// CodeStaffRemoved — a staff member was hard-deleted (#7, DELETE /owner/staff/:id). 200.
	CodeStaffRemoved = codes.New("SV-AUTH-OK-0013", "auth.staff_removed", codes.SevOK, http.StatusOK)
	// account-security success codes (#1/#2/#4).
	CodePasswordChanged   = codes.New("SV-AUTH-OK-0014", "auth.password_changed", codes.SevOK, http.StatusOK)
	CodeTotpEnrolled      = codes.New("SV-AUTH-OK-0015", "auth.totp_enrolled", codes.SevOK, http.StatusOK)
	CodeTotpEnabled       = codes.New("SV-AUTH-OK-0016", "auth.totp_enabled", codes.SevOK, http.StatusOK)
	CodeTotpDisabled      = codes.New("SV-AUTH-OK-0017", "auth.totp_disabled", codes.SevOK, http.StatusOK)
	CodeTwoFactorStatus   = codes.New("SV-AUTH-OK-0018", "auth.two_factor_status", codes.SevOK, http.StatusOK)
	CodeBackupRegenerated = codes.New("SV-AUTH-OK-0019", "auth.backup_codes_regenerated", codes.SevOK, http.StatusOK)
	CodeSessions          = codes.New("SV-AUTH-OK-0020", "auth.sessions", codes.SevOK, http.StatusOK)
	CodeSessionRevoked    = codes.New("SV-AUTH-OK-0021", "auth.session_revoked", codes.SevOK, http.StatusOK)
	// cross-app login handoff (sprint 011). CodeCodeIssued — /auth/authorize minted a one-time code
	// for a validated target+redirect; carries {code, redirectUri}, 200. CodeCodeExchanged —
	// /auth/exchange burned a valid code and returned the token pair; carries the usual TokenView, 200.
	CodeCodeIssued    = codes.New("SV-AUTH-OK-0022", "auth.code_issued", codes.SevOK, http.StatusOK)
	CodeCodeExchanged = codes.New("SV-AUTH-OK-0023", "auth.code_exchanged", codes.SevOK, http.StatusOK)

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
	CodeRoleNotFound      = codes.New("SV-AUTH-ERR-0113", "auth.role_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeCannotAssignOwner = codes.New("SV-AUTH-ERR-0114", "auth.cannot_assign_owner_role", codes.SevBusinessRule, http.StatusConflict)
	// CodeStaffAlreadyInRole — sprint 021 (D13): the invited identity already holds this exact role in
	// this business (a duplicate membership). An identity may hold OTHER roles here or be staff elsewhere;
	// only the exact (identity, business, role) triple is rejected. 409.
	// F-001 (sprint 022 stage 0): a disabled member can no longer sign in, hand off or refresh.
	CodeAccessDisabled = codes.New("SV-AUTH-ERR-0140", "auth.access_disabled", codes.SevForbidden, http.StatusForbidden)

	CodeStaffAlreadyInRole = codes.New("SV-AUTH-ERR-0126", "auth.staff_already_in_role", codes.SevBusinessRule, http.StatusConflict)
	// account-security failures (#1/#2/#4).
	CodeWrongPassword    = codes.New("SV-AUTH-ERR-0115", "auth.wrong_password", codes.SevAuth, http.StatusUnauthorized) // current password incorrect
	CodeWeakPassword     = codes.New("SV-AUTH-ERR-0116", "auth.weak_password", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeTotpNotEnrolling = codes.New("SV-AUTH-ERR-0117", "auth.totp_not_enrolling", codes.SevBusinessRule, http.StatusConflict) // verify/enable with no staged secret
	CodeTotpWrong        = codes.New("SV-AUTH-ERR-0118", "auth.totp_wrong", codes.SevAuth, http.StatusUnauthorized)             // bad TOTP code
	CodeTotpNotEnabled   = codes.New("SV-AUTH-ERR-0119", "auth.totp_not_enabled", codes.SevBusinessRule, http.StatusConflict)   // disable/regen when 2FA off
	CodeSessionNotFound  = codes.New("SV-AUTH-ERR-0120", "auth.session_not_found", codes.SevNotFound, http.StatusNotFound)

	CodeBranchNotFound = codes.New("SV-AUTH-ERR-0121", "auth.branch_not_found", codes.SevBodyValidation, http.StatusUnprocessableEntity) // #11: a branchId isn't a branch of this business

	// cross-app login handoff (sprint 011) failures — each its own branch.
	// CodeRedirectNotAllowed — the authorize redirectUri's origin (or the target slug) isn't permitted;
	// rejected BEFORE minting (open-redirect guard, §3). 422.
	CodeRedirectNotAllowed = codes.New("SV-AUTH-ERR-0122", "auth.redirect_not_allowed", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	// CodeCodeInvalid — exchange of a code that doesn't exist: never minted, already used, or expired.
	// One code for all three (no "wrong vs expired vs used" oracle). 401.
	CodeCodeInvalid = codes.New("SV-AUTH-ERR-0123", "auth.code_invalid_or_expired", codes.SevAuth, http.StatusUnauthorized)
	// CodeCodeIPMismatch — the IP exchanging the code differs from the IP it was minted for. 401.
	CodeCodeIPMismatch = codes.New("SV-AUTH-ERR-0124", "auth.code_ip_mismatch", codes.SevAuth, http.StatusUnauthorized)
	// CodeCodeAudienceMismatch — the app exchanging the code (X-Servd-App slug → audience) doesn't match
	// the audience the code was bound to (e.g. an owner code exchanged by the admin app). 403.
	CodeCodeAudienceMismatch = codes.New("SV-AUTH-ERR-0125", "auth.code_audience_mismatch", codes.SevForbidden, http.StatusForbidden)
)

func init() {
	for k, v := range map[string]string{
		"auth.signed_up":                    "Your account is ready.",
		"auth.otp_sent":                     "We've sent you a code.",
		"auth.logged_in":                    "Welcome back.",
		"auth.refreshed":                    "Session refreshed.",
		"auth.pin_ok":                       "Unlocked.",
		"auth.signed_out":                   "Signed out.",
		"auth.me":                           "OK",
		"auth.role_saved":                   "Role saved.",
		"auth.staff_saved":                  "Staff member saved.",
		"auth.staff_updated":                "Staff member updated.",
		"auth.staff_removed":                "Staff member removed.",
		"auth.staff_list":                   "OK",
		"auth.accesses_listed":              "OK",
		"auth.onboarding_business_created":  "Restaurant created.",
		"auth.onboarding_progress":          "OK",
		"auth.onboarding_complete":          "You’re all set.",
		"auth.onboarding_checkout_required": "Add a payment method to finish setting up.",
		"auth.signed_up_identity":           "Account created.",
		"auth.password_changed":             "Your password has been changed.",
		"auth.totp_enrolled":                "Scan the code with your authenticator app, then enter a code to turn on two-step verification.",
		"auth.totp_enabled":                 "Two-step verification is on. Save your backup codes.",
		"auth.totp_disabled":                "Two-step verification is off.",
		"auth.two_factor_status":            "OK",
		"auth.backup_codes_regenerated":     "New backup codes generated. Save them — the old ones no longer work.",
		"auth.sessions":                     "OK",
		"auth.session_revoked":              "Signed out of that device.",
		"auth.wrong_password":               "That current password isn't right.",
		"auth.weak_password":                "Your new password is too short.",
		"auth.totp_not_enrolling":           "Start two-step setup again — there's nothing to verify.",
		"auth.totp_wrong":                   "That code isn't right. Try again.",
		"auth.totp_not_enabled":             "Two-step verification isn't on.",
		"auth.session_not_found":            "We couldn't find that device session.",
		"auth.branch_not_found":             "One of the selected branches isn't part of this business.",
		"auth.challenge_issued":             "We've sent you a code.",
		"auth.role_not_found":               "We couldn't find that role.",
		"auth.cannot_assign_owner_role":     "You can't assign the owner role to a staff member.",
		"auth.staff_already_in_role":        "That person already has this role in this restaurant.",
		"auth.otp_resend_too_soon":          "Please wait a moment before requesting another code.",
		"auth.otp_no_challenge":             "That code has expired. Request a new one.",
		"auth.otp_wrong":                    "That code isn't right. Try again.",
		"auth.otp_too_many":                 "Too many attempts. Request a new code.",
		"auth.invalid_refresh":              "Your session has expired. Please sign in again.",
		"auth.pin_wrong":                    "That PIN isn't right.",
		"auth.pin_locked":                   "This device is locked. A manager must unlock it.",
		"auth.user_not_found":               "We couldn't find that account.",
		"auth.email_taken":                  "An account with that email already exists.",
		"auth.validation":                   "Please check the details you entered.",
		"auth.role_limit":                   "You've reached your plan's limit for custom roles.",
		"auth.otp_send_failed":              "We couldn't send your code right now. Please try again.",
		"auth.persist":                      "Something went wrong saving that. Please try again.",
		"auth.code_issued":                  "OK",
		"auth.code_exchanged":               "Signed in.",
		"auth.redirect_not_allowed":         "That sign-in destination isn't allowed.",
		"auth.code_invalid_or_expired":      "This sign-in link has expired. Please sign in again.",
		"auth.code_ip_mismatch":             "This sign-in link can't be used from here. Please sign in again.",
		"auth.code_audience_mismatch":       "This sign-in link is for a different app.",
		"auth.access_disabled":              "Your access to this restaurant has been paused. Ask the owner to restore it.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"auth.signed_up", "auth.otp_sent", "auth.logged_in", "auth.refreshed", "auth.pin_ok",
		"auth.signed_out", "auth.me", "auth.role_saved", "auth.staff_saved", "auth.staff_list", "auth.accesses_listed",
		"auth.onboarding_business_created", "auth.onboarding_progress", "auth.onboarding_complete", "auth.onboarding_checkout_required",
		"auth.signed_up_identity",
		"auth.challenge_issued", "auth.staff_updated", "auth.staff_removed",
		"auth.password_changed", "auth.totp_enrolled", "auth.totp_enabled", "auth.totp_disabled",
		"auth.two_factor_status", "auth.backup_codes_regenerated", "auth.sessions", "auth.session_revoked",
		"auth.wrong_password", "auth.weak_password", "auth.totp_not_enrolling", "auth.totp_wrong",
		"auth.totp_not_enabled", "auth.session_not_found",
		"auth.otp_resend_too_soon", "auth.otp_no_challenge", "auth.otp_wrong", "auth.otp_too_many",
		"auth.invalid_refresh", "auth.pin_wrong", "auth.pin_locked", "auth.user_not_found",
		"auth.email_taken", "auth.validation", "auth.role_limit", "auth.otp_send_failed", "auth.persist",
		"auth.role_not_found", "auth.cannot_assign_owner_role", "auth.staff_already_in_role", "auth.branch_not_found",
		"auth.code_issued", "auth.code_exchanged", "auth.redirect_not_allowed",
		"auth.code_invalid_or_expired", "auth.code_ip_mismatch", "auth.code_audience_mismatch",
		"auth.access_disabled",
	}
}

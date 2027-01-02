package admin

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Admin module codes (RFC §7). SV-ADMIN-… namespace. Admin is the platform operator console:
// login (OTP → aud:admin token), runtime config/flags, provider switching, the businesses console
// (suspend/reactivate), money ops (refund / payout-retry), the ops dashboard, and trace-a-code.
// Every branch carries a distinct identity, separate from its HTTP status.
var (
	// --- auth / session ---
	CodeOTPSent  = codes.New("SV-ADMIN-OK-0001", "admin.otp_sent", codes.SevOK, http.StatusOK)
	CodeLoggedIn = codes.New("SV-ADMIN-OK-0002", "admin.logged_in", codes.SevOK, http.StatusOK)
	CodeMe       = codes.New("SV-ADMIN-OK-0003", "admin.me", codes.SevOK, http.StatusOK)

	// --- config / flags / providers ---
	CodeConfigList   = codes.New("SV-ADMIN-OK-0010", "admin.config_list", codes.SevOK, http.StatusOK)
	CodeConfigSet    = codes.New("SV-ADMIN-OK-0011", "admin.config_set", codes.SevOK, http.StatusOK)
	CodeProviderList = codes.New("SV-ADMIN-OK-0012", "admin.provider_list", codes.SevOK, http.StatusOK)
	CodeProviderSet  = codes.New("SV-ADMIN-OK-0013", "admin.provider_set", codes.SevOK, http.StatusOK)

	// --- businesses console ---
	CodeBusinessList        = codes.New("SV-ADMIN-OK-0020", "admin.business_list", codes.SevOK, http.StatusOK)
	CodeBusinessDetail      = codes.New("SV-ADMIN-OK-0021", "admin.business_detail", codes.SevOK, http.StatusOK)
	CodeBusinessSuspended   = codes.New("SV-ADMIN-OK-0022", "admin.business_suspended", codes.SevOK, http.StatusOK)
	CodeBusinessReactivated = codes.New("SV-ADMIN-OK-0023", "admin.business_reactivated", codes.SevOK, http.StatusOK)

	// --- money ops ---
	CodeRefundIssued  = codes.New("SV-ADMIN-OK-0030", "admin.refund_issued", codes.SevOK, http.StatusOK)
	CodePayoutRetried = codes.New("SV-ADMIN-OK-0031", "admin.payout_retried", codes.SevOK, http.StatusOK)

	// --- dashboards / trace ---
	CodeDashboard = codes.New("SV-ADMIN-OK-0040", "admin.dashboard", codes.SevOK, http.StatusOK)
	CodeCodeList  = codes.New("SV-ADMIN-OK-0041", "admin.code_list", codes.SevOK, http.StatusOK)
	CodeCodeTrace = codes.New("SV-ADMIN-OK-0042", "admin.code_trace", codes.SevOK, http.StatusOK)
	CodeAuditList = codes.New("SV-ADMIN-OK-0043", "admin.audit_list", codes.SevOK, http.StatusOK)

	// --- operators ---
	CodeAdminList    = codes.New("SV-ADMIN-OK-0050", "admin.admin_list", codes.SevOK, http.StatusOK)
	CodeAdminCreated = codes.New("SV-ADMIN-OK-0051", "admin.admin_created", codes.SevOK, http.StatusCreated)
	CodeAdminUpdated = codes.New("SV-ADMIN-OK-0052", "admin.admin_updated", codes.SevOK, http.StatusOK)

	// --- validation ---
	CodeValidation  = codes.New("SV-ADMIN-ERR-0001", "admin.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadProvider = codes.New("SV-ADMIN-ERR-0002", "admin.bad_provider", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadRole     = codes.New("SV-ADMIN-ERR-0003", "admin.bad_role", codes.SevBodyValidation, http.StatusUnprocessableEntity)

	// --- operator grants (sprint 022 stage 0, F-031) ---
	CodeCannotGrant    = codes.New("SV-ADMIN-ERR-0004", "admin.cannot_grant", codes.SevForbidden, http.StatusForbidden)
	CodeSelfChange     = codes.New("SV-ADMIN-ERR-0005", "admin.self_change", codes.SevForbidden, http.StatusForbidden)
	CodeLastSuperAdmin = codes.New("SV-ADMIN-ERR-0006", "admin.last_super_admin", codes.SevConflict, http.StatusConflict)

	// --- auth failures ---
	CodeBadCredentials = codes.New("SV-ADMIN-ERR-0010", "admin.bad_credentials", codes.SevAuth, http.StatusUnauthorized)
	CodeNotAnAdmin     = codes.New("SV-ADMIN-ERR-0011", "admin.not_an_admin", codes.SevAuth, http.StatusUnauthorized)
	CodeOTPResendSoon  = codes.New("SV-ADMIN-ERR-0012", "admin.otp_resend_soon", codes.SevConflict, http.StatusTooManyRequests)
	CodeOTPExpired     = codes.New("SV-ADMIN-ERR-0013", "admin.otp_expired", codes.SevAuth, http.StatusUnauthorized)
	CodeOTPWrong       = codes.New("SV-ADMIN-ERR-0014", "admin.otp_wrong", codes.SevAuth, http.StatusUnauthorized)
	CodeOTPTooMany     = codes.New("SV-ADMIN-ERR-0015", "admin.otp_too_many", codes.SevAuth, http.StatusUnauthorized)

	// --- not found ---
	CodeBusinessNotFound = codes.New("SV-ADMIN-ERR-0020", "admin.business_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeCodeNotFound     = codes.New("SV-ADMIN-ERR-0021", "admin.code_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeOperatorExists   = codes.New("SV-ADMIN-ERR-0023", "admin.operator_exists", codes.SevConflict, http.StatusConflict)
	CodeAdminNotFound    = codes.New("SV-ADMIN-ERR-0022", "admin.admin_not_found", codes.SevNotFound, http.StatusNotFound)

	// --- conflict ---
	CodeNotSuspendable   = codes.New("SV-ADMIN-ERR-0030", "admin.not_suspendable", codes.SevConflict, http.StatusConflict)
	CodeNotReactivatable = codes.New("SV-ADMIN-ERR-0031", "admin.not_reactivatable", codes.SevConflict, http.StatusConflict)

	// --- server / persistence ---
	CodePersist = codes.New("SV-ADMIN-ERR-0040", "admin.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"admin.otp_sent":             "If that email is an operator, a code is on its way.",
		"admin.logged_in":            "Signed in.",
		"admin.me":                   "OK",
		"admin.config_list":          "OK",
		"admin.config_set":           "Setting updated.",
		"admin.provider_list":        "OK",
		"admin.provider_set":         "Active provider switched.",
		"admin.business_list":        "OK",
		"admin.business_detail":      "OK",
		"admin.business_suspended":   "Business suspended.",
		"admin.business_reactivated": "Business reactivated.",
		"admin.refund_issued":        "Refund issued.",
		"admin.payout_retried":       "Payout re-queued.",
		"admin.dashboard":            "OK",
		"admin.code_list":            "OK",
		"admin.code_trace":           "OK",
		"admin.audit_list":           "OK",
		"admin.admin_list":           "OK",
		"admin.admin_created":        "Operator added.",
		"admin.admin_updated":        "Operator updated.",
		"admin.validation":           "Some fields need attention.",
		"admin.bad_provider":         "That provider isn't available.",
		"admin.bad_role":             "That isn't a valid admin role.",
		"admin.operator_exists":      "An operator with that email already exists.",
		"admin.cannot_grant":         "You can only give or change roles whose permissions you hold yourself.",
		"admin.self_change":          "You can't change your own role or deactivate yourself.",
		"admin.last_super_admin":     "There must always be at least one active super admin.",
		"admin.bad_credentials":      "That didn't match. Check the code and try again.",
		"admin.not_an_admin":         "That didn't match. Check the code and try again.",
		"admin.otp_resend_soon":      "Hang on a moment before requesting another code.",
		"admin.otp_expired":          "That code has expired. Request a new one.",
		"admin.otp_wrong":            "That code isn't right.",
		"admin.otp_too_many":         "Too many attempts. Request a new code.",
		"admin.business_not_found":   "No such business.",
		"admin.code_not_found":       "No such code.",
		"admin.admin_not_found":      "No such operator.",
		"admin.not_suspendable":      "That business can't be suspended from its current state.",
		"admin.not_reactivatable":    "That business isn't suspended.",
		"admin.persist":              "Something went wrong on our end. Please try again.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

// requiredMessageKeys asserts every code's message is registered (checked in Init).
func requiredMessageKeys() []string {
	return []string{
		"admin.otp_sent", "admin.logged_in", "admin.me",
		"admin.config_list", "admin.config_set", "admin.provider_list", "admin.provider_set",
		"admin.business_list", "admin.business_detail", "admin.business_suspended", "admin.business_reactivated",
		"admin.refund_issued", "admin.payout_retried",
		"admin.dashboard", "admin.code_list", "admin.code_trace", "admin.audit_list",
		"admin.admin_list", "admin.admin_created", "admin.admin_updated",
		"admin.validation", "admin.bad_provider", "admin.bad_role", "admin.operator_exists",
		"admin.cannot_grant", "admin.self_change", "admin.last_super_admin",
		"admin.bad_credentials", "admin.not_an_admin", "admin.otp_resend_soon",
		"admin.otp_expired", "admin.otp_wrong", "admin.otp_too_many",
		"admin.business_not_found", "admin.code_not_found", "admin.admin_not_found",
		"admin.not_suspendable", "admin.not_reactivatable", "admin.persist",
	}
}

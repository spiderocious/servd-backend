package business

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Business module codes (RFC §4a). SV-BIZ-… namespace — distinct per logical branch so a reader
// can tell exactly which path ran from the code alone.
var (
	// success
	CodeProfile       = codes.New("SV-BIZ-OK-0001", "biz.profile", codes.SevOK, http.StatusOK)
	CodeProfileSaved  = codes.New("SV-BIZ-OK-0002", "biz.profile_saved", codes.SevOK, http.StatusOK)
	CodeBranches      = codes.New("SV-BIZ-OK-0003", "biz.branches", codes.SevOK, http.StatusOK)
	CodeBranchSaved   = codes.New("SV-BIZ-OK-0004", "biz.branch_saved", codes.SevOK, http.StatusCreated)
	CodeBranchUpdated = codes.New("SV-BIZ-OK-0005", "biz.branch_updated", codes.SevOK, http.StatusOK)
	CodeAreas         = codes.New("SV-BIZ-OK-0006", "biz.areas", codes.SevOK, http.StatusOK)
	CodeAreaSaved     = codes.New("SV-BIZ-OK-0007", "biz.area_saved", codes.SevOK, http.StatusCreated)
	CodeDevices       = codes.New("SV-BIZ-OK-0008", "biz.devices", codes.SevOK, http.StatusOK)
	CodeDeviceSaved   = codes.New("SV-BIZ-OK-0009", "biz.device_saved", codes.SevOK, http.StatusCreated)
	CodeDeviceLocked  = codes.New("SV-BIZ-OK-0010", "biz.device_locked", codes.SevOK, http.StatusOK)
	CodeSettings      = codes.New("SV-BIZ-OK-0011", "biz.settings", codes.SevOK, http.StatusOK)
	CodeSettingsSaved = codes.New("SV-BIZ-OK-0012", "biz.settings_saved", codes.SevOK, http.StatusOK)
	// CodeAuditList — the owner's own audit log (#14), newest first, business-scoped.
	CodeAuditList = codes.New("SV-BIZ-OK-0013", "biz.audit_list", codes.SevOK, http.StatusOK)
	// CodeOnboarding — the dashboard setup-progress card (#28): steps + derived progress + dismissed.
	CodeOnboarding = codes.New("SV-BIZ-OK-0014", "biz.onboarding", codes.SevOK, http.StatusOK)
	// CodeAccountDeleted — the business was soft-deleted (owner gap c, danger zone).
	CodeAccountDeleted = codes.New("SV-BIZ-OK-0015", "biz.account_deleted", codes.SevOK, http.StatusOK)

	// failures — each a distinct branch
	CodeValidation               = codes.New("SV-BIZ-ERR-0001", "biz.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBranchNotFound           = codes.New("SV-BIZ-ERR-0002", "biz.branch_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeAreaNotFound             = codes.New("SV-BIZ-ERR-0003", "biz.area_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeDeviceNotFound           = codes.New("SV-BIZ-ERR-0004", "biz.device_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeNotFound                 = codes.New("SV-BIZ-ERR-0005", "biz.not_found", codes.SevNotFound, http.StatusNotFound)
	CodeDefaultBranchUndeletable = codes.New("SV-BIZ-ERR-0006", "biz.default_branch_undeletable", codes.SevBusinessRule, http.StatusConflict)
	CodePersist                  = codes.New("SV-BIZ-ERR-0007", "biz.persist", codes.SevServerFault, http.StatusInternalServerError)
	// CodeConfirmNameMismatch — the typed confirmation name didn't match the business name (gap c).
	CodeConfirmNameMismatch = codes.New("SV-BIZ-ERR-0008", "biz.confirm_name_mismatch", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	// CodeAlreadyDeleted — the business is already soft-deleted (gap c); the delete is a no-op.
	CodeAlreadyDeleted = codes.New("SV-BIZ-ERR-0009", "biz.already_deleted", codes.SevBusinessRule, http.StatusConflict)
)

func init() {
	for k, v := range map[string]string{
		"biz.profile":                    "OK",
		"biz.profile_saved":              "Your business profile is updated.",
		"biz.branches":                   "OK",
		"biz.branch_saved":               "Branch added.",
		"biz.branch_updated":             "Branch updated.",
		"biz.areas":                      "OK",
		"biz.area_saved":                 "Area added.",
		"biz.devices":                    "OK",
		"biz.device_saved":               "Device added.",
		"biz.device_locked":              "Device updated.",
		"biz.settings":                   "OK",
		"biz.settings_saved":             "Settings saved.",
		"biz.audit_list":                 "OK",
		"biz.onboarding":                 "OK",
		"biz.account_deleted":            "Your restaurant account has been deleted.",
		"biz.confirm_name_mismatch":      "The name you typed doesn't match your restaurant's name.",
		"biz.already_deleted":            "This account has already been deleted.",
		"biz.validation":                 "Please check the details you entered.",
		"biz.branch_not_found":           "We couldn't find that branch.",
		"biz.area_not_found":             "We couldn't find that area.",
		"biz.device_not_found":           "We couldn't find that device.",
		"biz.not_found":                  "We couldn't find that.",
		"biz.default_branch_undeletable": "The main branch can't be removed.",
		"biz.persist":                    "Something went wrong saving that. Please try again.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"biz.profile", "biz.profile_saved", "biz.branches", "biz.branch_saved", "biz.branch_updated",
		"biz.areas", "biz.area_saved", "biz.devices", "biz.device_saved", "biz.device_locked",
		"biz.settings", "biz.settings_saved", "biz.audit_list", "biz.onboarding", "biz.account_deleted",
		"biz.validation", "biz.confirm_name_mismatch", "biz.already_deleted", "biz.branch_not_found",
		"biz.area_not_found", "biz.device_not_found", "biz.not_found",
		"biz.default_branch_undeletable", "biz.persist",
	}
}

package config

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Config/reference-data module codes (RFC §3j, §4c). SV-CFG-… namespace.
var (
	CodeRates        = codes.New("SV-CFG-OK-0001", "cfg.rates", codes.SevOK, http.StatusOK)
	CodePublic       = codes.New("SV-CFG-OK-0002", "cfg.public", codes.SevOK, http.StatusOK)
	CodeCallReasons  = codes.New("SV-CFG-OK-0003", "cfg.call_reasons", codes.SevOK, http.StatusOK)
	CodeReasonSaved  = codes.New("SV-CFG-OK-0004", "cfg.reason_saved", codes.SevOK, http.StatusCreated)
	CodeReasonUpdated = codes.New("SV-CFG-OK-0005", "cfg.reason_updated", codes.SevOK, http.StatusOK)
	CodeReasonRemoved = codes.New("SV-CFG-OK-0006", "cfg.reason_removed", codes.SevOK, http.StatusOK)
	CodeRefData      = codes.New("SV-CFG-OK-0007", "cfg.ref_data", codes.SevOK, http.StatusOK)

	CodeValidation   = codes.New("SV-CFG-ERR-0001", "cfg.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeReasonNotFound = codes.New("SV-CFG-ERR-0002", "cfg.reason_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeSystemReasonLocked = codes.New("SV-CFG-ERR-0003", "cfg.system_reason_locked", codes.SevBusinessRule, http.StatusConflict)
	CodePersist      = codes.New("SV-CFG-ERR-0004", "cfg.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"cfg.rates":          "OK",
		"cfg.public":         "OK",
		"cfg.call_reasons":   "OK",
		"cfg.reason_saved":   "Call reason added.",
		"cfg.reason_updated": "Call reason updated.",
		"cfg.reason_removed": "Call reason removed.",
		"cfg.ref_data":       "OK",
		"cfg.validation":     "Please check the details you entered.",
		"cfg.reason_not_found": "We couldn't find that call reason.",
		"cfg.system_reason_locked": "Default reasons can't be removed — deactivate them instead.",
		"cfg.persist":        "Something went wrong. Please try again.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"cfg.rates", "cfg.public", "cfg.call_reasons", "cfg.reason_saved", "cfg.reason_updated",
		"cfg.reason_removed", "cfg.ref_data", "cfg.validation", "cfg.reason_not_found",
		"cfg.system_reason_locked", "cfg.persist",
	}
}

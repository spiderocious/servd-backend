package tax

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Tax module codes (RFC §3f.vi). SV-TAX-… namespace.
var (
	CodeRules       = codes.New("SV-TAX-OK-0001", "tax.rules", codes.SevOK, http.StatusOK)
	CodeRuleSaved   = codes.New("SV-TAX-OK-0002", "tax.rule_saved", codes.SevOK, http.StatusCreated)
	CodeRuleUpdated = codes.New("SV-TAX-OK-0003", "tax.rule_updated", codes.SevOK, http.StatusOK)
	CodeRuleRemoved = codes.New("SV-TAX-OK-0004", "tax.rule_removed", codes.SevOK, http.StatusOK)
	CodePreview     = codes.New("SV-TAX-OK-0005", "tax.preview", codes.SevOK, http.StatusOK)

	CodeValidation   = codes.New("SV-TAX-ERR-0001", "tax.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeRuleNotFound = codes.New("SV-TAX-ERR-0002", "tax.rule_not_found", codes.SevNotFound, http.StatusNotFound)
	CodePersist      = codes.New("SV-TAX-ERR-0003", "tax.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"tax.rules":          "OK",
		"tax.rule_saved":     "Tax rule added.",
		"tax.rule_updated":   "Tax rule updated.",
		"tax.rule_removed":   "Tax rule removed.",
		"tax.preview":        "OK",
		"tax.validation":     "Please check the tax rule details.",
		"tax.rule_not_found": "We couldn't find that tax rule.",
		"tax.persist":        "Something went wrong. Please try again.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"tax.rules", "tax.rule_saved", "tax.rule_updated", "tax.rule_removed", "tax.preview",
		"tax.validation", "tax.rule_not_found", "tax.persist",
	}
}

package lead

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// This module's success/error codes (RFC §2d-bis, §4a.i). Registered once at package init;
// the central registry panics on a duplicate. The message keys resolve from the shared
// message registry — the text itself is registered there (messages package) and re-asserted
// here so a missing key fails at boot.

var (
	// CodeCreated — a lead was captured.
	CodeCreated = codes.New("SV-LEAD-OK-0001", "lead.created", codes.SevOK, http.StatusCreated)
	// CodeDuplicate — the same lead (by dedupe key) already exists; treated as a soft success-ish 200.
	CodeDuplicate = codes.New("SV-LEAD-OK-0002", "lead.duplicate", codes.SevOK, http.StatusOK)
	// CodeValidation — the submitted lead failed field validation.
	CodeValidation = codes.New("SV-LEAD-ERR-0001", "lead.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	// CodePersist — the lead could not be stored (upstream/datastore fault).
	CodePersist = codes.New("SV-LEAD-ERR-0002", "request.server_fault", codes.SevServerFault, http.StatusInternalServerError)
)

// requiredMessageKeys are asserted present at boot (RFC §4b.ii).
func requiredMessageKeys() []string {
	return []string{"lead.created", "lead.duplicate", "lead.validation"}
}

// ensure the messages package is linked and keys are known at boot-check time.
var _ = messages.DefaultLocale

package support

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Support module codes (C-07). SV-SUP-… namespace.
var (
	CodeReceived   = codes.New("SV-SUP-OK-0001", "support.received", codes.SevOK, http.StatusCreated)
	CodeValidation = codes.New("SV-SUP-ERR-0001", "support.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodePersist    = codes.New("SV-SUP-ERR-0040", "support.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	messages.Register(messages.DefaultLocale, "support.received", "Thanks — we’ve got your message and will get back to you.")
	messages.Register(messages.DefaultLocale, "support.validation", "Please check the details you entered.")
	messages.Register(messages.DefaultLocale, "support.persist", "We couldn’t save your message just now. Please try again.")
}

func requiredMessageKeys() []string {
	return []string{"support.received", "support.validation", "support.persist"}
}

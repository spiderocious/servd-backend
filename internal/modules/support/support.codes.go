package support

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Support module codes (C-07). SV-SUP-… namespace.
var (
	CodeReceived       = codes.New("SV-SUP-OK-0001", "support.received", codes.SevOK, http.StatusCreated)
	CodeValidation     = codes.New("SV-SUP-ERR-0001", "support.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeTicketList     = codes.New("SV-SUP-OK-0002", "support.ticket_list", codes.SevOK, http.StatusOK)
	CodeTicket         = codes.New("SV-SUP-OK-0003", "support.ticket", codes.SevOK, http.StatusOK)
	CodeReplied        = codes.New("SV-SUP-OK-0004", "support.replied", codes.SevOK, http.StatusCreated)
	CodeTicketUpdated  = codes.New("SV-SUP-OK-0005", "support.ticket_updated", codes.SevOK, http.StatusOK)
	CodeUnread         = codes.New("SV-SUP-OK-0006", "support.unread", codes.SevOK, http.StatusOK)
	CodeNoteAdded      = codes.New("SV-SUP-OK-0007", "support.note_added", codes.SevOK, http.StatusCreated)
	CodeTicketNotFound = codes.New("SV-SUP-ERR-0010", "support.ticket_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeBadStatus      = codes.New("SV-SUP-ERR-0002", "support.bad_status", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodePersist        = codes.New("SV-SUP-ERR-0040", "support.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	messages.Register(messages.DefaultLocale, "support.received", "Thanks — we’ve got your message and will get back to you.")
	messages.Register(messages.DefaultLocale, "support.validation", "Please check the details you entered.")
	messages.Register(messages.DefaultLocale, "support.ticket_list", "OK")
	messages.Register(messages.DefaultLocale, "support.ticket", "OK")
	messages.Register(messages.DefaultLocale, "support.replied", "Sent.")
	messages.Register(messages.DefaultLocale, "support.ticket_updated", "Updated.")
	messages.Register(messages.DefaultLocale, "support.unread", "OK")
	messages.Register(messages.DefaultLocale, "support.note_added", "Note added.")
	messages.Register(messages.DefaultLocale, "support.ticket_not_found", "We couldn’t find that conversation.")
	messages.Register(messages.DefaultLocale, "support.bad_status", "That status isn’t valid.")
	messages.Register(messages.DefaultLocale, "support.persist", "We couldn’t save your message just now. Please try again.")
}

func requiredMessageKeys() []string {
	return []string{"support.received", "support.validation", "support.persist", "support.ticket_list", "support.ticket", "support.replied", "support.ticket_updated", "support.unread", "support.note_added", "support.ticket_not_found", "support.bad_status"}
}

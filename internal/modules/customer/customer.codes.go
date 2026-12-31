package customer

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Customers section (sprint 019 F3). SV-CUST-… namespace. One customer = the roll-up of a business's
// orders that share a guest_phone. Every branch carries a distinct identity, separate from HTTP status.
var (
	// success
	CodeList    = codes.New("SV-CUST-OK-0001", "customer.list", codes.SevOK, http.StatusOK)
	CodeDetail  = codes.New("SV-CUST-OK-0002", "customer.detail", codes.SevOK, http.StatusOK)
	CodeOrders  = codes.New("SV-CUST-OK-0003", "customer.orders", codes.SevOK, http.StatusOK)
	CodeUsual   = codes.New("SV-CUST-OK-0004", "customer.usual", codes.SevOK, http.StatusOK)
	CodeNotes       = codes.New("SV-CUST-OK-0005", "customer.notes", codes.SevOK, http.StatusOK)
	CodeDeleted     = codes.New("SV-CUST-OK-0006", "customer.deleted", codes.SevOK, http.StatusOK)
	CodeStaffNotes  = codes.New("SV-CUST-OK-0007", "customer.staff_notes", codes.SevOK, http.StatusOK)
	CodeNoteCreated = codes.New("SV-CUST-OK-0008", "customer.note_created", codes.SevOK, http.StatusCreated)

	// errors
	CodeNotFound     = codes.New("SV-CUST-ERR-0010", "customer.not_found", codes.SevNotFound, http.StatusNotFound)
	CodePersist      = codes.New("SV-CUST-ERR-0001", "customer.persist", codes.SevServerFault, http.StatusInternalServerError)
	CodeNoteEmpty    = codes.New("SV-CUST-ERR-0011", "customer.note_empty", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeNoteTooLong  = codes.New("SV-CUST-ERR-0012", "customer.note_too_long", codes.SevBodyValidation, http.StatusUnprocessableEntity)
)

func registerMessages() {
	for k, v := range map[string]string{
		"customer.list":          "OK",
		"customer.detail":        "OK",
		"customer.orders":        "OK",
		"customer.usual":         "OK",
		"customer.notes":         "OK",
		"customer.staff_notes":   "OK",
		"customer.note_created":  "Note added.",
		"customer.deleted":       "Customer removed. Their past orders stay in your reports without them.",
		"customer.not_found":     "We couldn't find that customer.",
		"customer.persist":       "Something went wrong loading customers.",
		"customer.note_empty":    "Write something before you add the note.",
		"customer.note_too_long": "That note is too long. Keep it under 1000 characters.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"customer.list", "customer.detail", "customer.orders", "customer.usual", "customer.notes",
		"customer.staff_notes", "customer.note_created", "customer.deleted", "customer.not_found",
		"customer.persist", "customer.note_empty", "customer.note_too_long",
	}
}

package lead

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// This module's success/error codes (RFC §2d-bis, §4a.i). Registered once at init; the central
// registry panics on a duplicate. Message keys resolve from the shared message registry.
//
// The HTTP statuses map to the landing-page contract (demo-request-api.md §Response):
//   created / already-booked → 2xx   |   slot taken → 409   |   bad field → 422   |   bad JSON → 400

var (
	// CodeBooked — the demo request was captured and the slot booked.
	CodeBooked = codes.New("SV-DEMO-OK-0001", "demo.booked", codes.SevOK, http.StatusCreated)
	// CodeDuplicate — same requestId already saved; return 2xx without booking again (spec §Duplicates).
	CodeDuplicate = codes.New("SV-DEMO-OK-0002", "demo.duplicate", codes.SevOK, http.StatusOK)
	// CodeSlotTaken — the chosen meeting slot is already booked (spec §Double bookings → 409).
	CodeSlotTaken = codes.New("SV-DEMO-ERR-0001", "demo.slot_taken", codes.SevConflict, http.StatusConflict)
	// CodeValidation — a field failed validation (spec §Validation).
	CodeValidation = codes.New("SV-DEMO-ERR-0002", "demo.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	// CodePersist — the request could not be stored (datastore fault).
	CodePersist = codes.New("SV-DEMO-ERR-0003", "request.server_fault", codes.SevServerFault, http.StatusInternalServerError)
	// CodeAvailability — the available-slots list for a date was returned successfully.
	CodeAvailability = codes.New("SV-DEMO-OK-0003", "demo.availability", codes.SevOK, http.StatusOK)
)

// requiredMessageKeys are asserted present at boot (RFC §4b.ii).
func requiredMessageKeys() []string {
	return []string{"demo.booked", "demo.duplicate", "demo.slot_taken", "demo.validation", "demo.availability"}
}

var _ = messages.DefaultLocale

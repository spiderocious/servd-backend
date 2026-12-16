package call

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Call module codes (RFC §3e.i, §3g.iii). SV-CALL-… namespace. Every branch of the call lifecycle —
// create (guest|kitchen), accept (first-wins vs already-taken), pass, done, cancel (staff|guest),
// the 1/2-min guest throttle — carries a distinct identity, separate from its HTTP status.
var (
	// success
	CodeCallCreated   = codes.New("SV-CALL-OK-0001", "call.created", codes.SevOK, http.StatusCreated)
	CodeCallDetail    = codes.New("SV-CALL-OK-0002", "call.detail", codes.SevOK, http.StatusOK)
	CodeCallList      = codes.New("SV-CALL-OK-0003", "call.list", codes.SevOK, http.StatusOK)
	CodeCallAccepted  = codes.New("SV-CALL-OK-0004", "call.accepted", codes.SevOK, http.StatusOK)
	CodeCallPassed    = codes.New("SV-CALL-OK-0005", "call.passed", codes.SevOK, http.StatusOK)
	CodeCallDone      = codes.New("SV-CALL-OK-0006", "call.done", codes.SevOK, http.StatusOK)
	CodeCallCancelled = codes.New("SV-CALL-OK-0007", "call.cancelled", codes.SevOK, http.StatusOK)

	// validation
	CodeValidation  = codes.New("SV-CALL-ERR-0001", "call.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeNoteTooLong = codes.New("SV-CALL-ERR-0002", "call.note_too_long", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadToken    = codes.New("SV-CALL-ERR-0003", "call.bad_token", codes.SevForbidden, http.StatusForbidden)

	// not found
	CodeCallNotFound = codes.New("SV-CALL-ERR-0010", "call.not_found", codes.SevNotFound, http.StatusNotFound)

	// conflicts (illegal transitions + throttle + first-wins)
	CodeThrottled     = codes.New("SV-CALL-ERR-0020", "call.throttled", codes.SevConflict, http.StatusTooManyRequests)
	CodeAlreadyTaken  = codes.New("SV-CALL-ERR-0021", "call.already_taken", codes.SevConflict, http.StatusConflict)
	CodeNotAccepted   = codes.New("SV-CALL-ERR-0022", "call.not_accepted", codes.SevConflict, http.StatusConflict)
	CodeAlreadyClosed = codes.New("SV-CALL-ERR-0023", "call.already_closed", codes.SevConflict, http.StatusConflict)

	// persistence
	CodePersist = codes.New("SV-CALL-ERR-0030", "call.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"call.created":        "A waiter has been called.",
		"call.detail":         "OK",
		"call.list":           "OK",
		"call.accepted":       "Call accepted.",
		"call.passed":         "Call passed back.",
		"call.done":           "Call completed.",
		"call.cancelled":      "Call cancelled.",
		"call.validation":     "Some fields need attention.",
		"call.note_too_long":  "A note can be at most 140 characters.",
		"call.bad_token":      "That table code isn't valid.",
		"call.not_found":      "We couldn't find that call.",
		"call.throttled":      "A waiter was just called for this table — please give it a moment.",
		"call.already_taken":  "Another waiter already took this call.",
		"call.not_accepted":   "That call hasn't been accepted yet.",
		"call.already_closed": "That call is already done or cancelled.",
		"call.persist":        "Something went wrong with the call.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"call.created", "call.detail", "call.list", "call.accepted", "call.passed", "call.done", "call.cancelled",
		"call.validation", "call.note_too_long", "call.bad_token", "call.not_found",
		"call.throttled", "call.already_taken", "call.not_accepted", "call.already_closed", "call.persist",
	}
}

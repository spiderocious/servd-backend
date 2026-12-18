package shift

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Shift module codes (RFC §3e.ii). SV-SHIFT-… namespace. Schedule-ahead CRUD (owner) + live
// on/break/resume/end (waiter); each illegal transition + the one-live-shift-per-user conflict
// carries a distinct identity.
var (
	// owner schedule
	CodeScheduled       = codes.New("SV-SHIFT-OK-0001", "shift.scheduled", codes.SevOK, http.StatusCreated)
	CodeScheduleList    = codes.New("SV-SHIFT-OK-0002", "shift.schedule_list", codes.SevOK, http.StatusOK)
	CodeScheduleUpdated = codes.New("SV-SHIFT-OK-0003", "shift.schedule_updated", codes.SevOK, http.StatusOK)
	CodeScheduleDeleted = codes.New("SV-SHIFT-OK-0004", "shift.schedule_deleted", codes.SevOK, http.StatusOK)

	// waiter "me"
	CodeMe      = codes.New("SV-SHIFT-OK-0010", "shift.me", codes.SevOK, http.StatusOK)
	CodeStarted = codes.New("SV-SHIFT-OK-0011", "shift.started", codes.SevOK, http.StatusOK)
	CodeBreak   = codes.New("SV-SHIFT-OK-0012", "shift.break", codes.SevOK, http.StatusOK)
	CodeResumed = codes.New("SV-SHIFT-OK-0013", "shift.resumed", codes.SevOK, http.StatusOK)
	CodeEnded   = codes.New("SV-SHIFT-OK-0014", "shift.ended", codes.SevOK, http.StatusOK)
	// CodeRoster — everyone currently on shift at a branch (GAP 10).
	CodeRoster  = codes.New("SV-SHIFT-OK-0015", "shift.roster", codes.SevOK, http.StatusOK)

	// validation
	CodeValidation = codes.New("SV-SHIFT-ERR-0001", "shift.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadWindow  = codes.New("SV-SHIFT-ERR-0002", "shift.bad_window", codes.SevBodyValidation, http.StatusUnprocessableEntity)

	// not found
	CodeNotFound = codes.New("SV-SHIFT-ERR-0010", "shift.not_found", codes.SevNotFound, http.StatusNotFound)

	// conflicts
	CodeAlreadyOnShift = codes.New("SV-SHIFT-ERR-0020", "shift.already_on", codes.SevConflict, http.StatusConflict)
	CodeNotOnShift     = codes.New("SV-SHIFT-ERR-0021", "shift.not_on", codes.SevConflict, http.StatusConflict)
	CodeNotOnBreak     = codes.New("SV-SHIFT-ERR-0022", "shift.not_on_break", codes.SevConflict, http.StatusConflict)
	CodeNotScheduled   = codes.New("SV-SHIFT-ERR-0023", "shift.not_scheduled", codes.SevConflict, http.StatusConflict)

	// persistence
	CodePersist = codes.New("SV-SHIFT-ERR-0030", "shift.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"shift.scheduled":        "Shift scheduled.",
		"shift.schedule_list":    "OK",
		"shift.schedule_updated": "Shift updated.",
		"shift.schedule_deleted": "Shift removed.",
		"shift.me":               "OK",
		"shift.started":          "You're on shift.",
		"shift.break":            "You're on break.",
		"shift.resumed":          "Welcome back.",
		"shift.ended":            "Shift ended.",
		"shift.roster":           "OK",
		"shift.validation":       "Some fields need attention.",
		"shift.bad_window":       "The shift's end must be after its start.",
		"shift.not_found":        "We couldn't find that shift.",
		"shift.already_on":       "You're already on a shift.",
		"shift.not_on":           "You're not on a shift.",
		"shift.not_on_break":     "You're not on a break.",
		"shift.not_scheduled":    "That shift isn't in the scheduled state.",
		"shift.persist":          "Something went wrong with the shift.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"shift.scheduled", "shift.schedule_list", "shift.schedule_updated", "shift.schedule_deleted",
		"shift.me", "shift.started", "shift.break", "shift.resumed", "shift.ended", "shift.roster",
		"shift.validation", "shift.bad_window", "shift.not_found",
		"shift.already_on", "shift.not_on", "shift.not_on_break", "shift.not_scheduled", "shift.persist",
	}
}

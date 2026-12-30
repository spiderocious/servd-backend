package table

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Table + QR module codes (RFC §10h, ui-detail §4.5). SV-TBL-… namespace. Each branch of table CRUD,
// pause/resume, menu-group assignment, QR issuance, and scan recording carries a distinct identity,
// separate from its HTTP status.
var (
	// success
	CodeTableCreated  = codes.New("SV-TBL-OK-0001", "table.created", codes.SevOK, http.StatusCreated)
	CodeTableList     = codes.New("SV-TBL-OK-0002", "table.list", codes.SevOK, http.StatusOK)
	CodeTableDetail   = codes.New("SV-TBL-OK-0003", "table.detail", codes.SevOK, http.StatusOK)
	CodeTableUpdated  = codes.New("SV-TBL-OK-0004", "table.updated", codes.SevOK, http.StatusOK)
	CodeTableDeleted  = codes.New("SV-TBL-OK-0005", "table.deleted", codes.SevOK, http.StatusOK)
	CodeTablePaused   = codes.New("SV-TBL-OK-0006", "table.paused", codes.SevOK, http.StatusOK)
	CodeTableResumed  = codes.New("SV-TBL-OK-0007", "table.resumed", codes.SevOK, http.StatusOK)
	CodeMenuGroupsSet = codes.New("SV-TBL-OK-0008", "table.menu_groups_set", codes.SevOK, http.StatusOK)
	CodeQR            = codes.New("SV-TBL-OK-0009", "table.qr", codes.SevOK, http.StatusOK)
	CodeScanRecorded  = codes.New("SV-TBL-OK-0010", "table.scan_recorded", codes.SevOK, http.StatusOK)
	CodeScanCount     = codes.New("SV-TBL-OK-0011", "table.scan_count", codes.SevOK, http.StatusOK)

	CodeBulkDone = codes.New("SV-TBL-OK-0013", "table.bulk_done", codes.SevOK, http.StatusOK)

	// validation
	CodeSlugChecked = codes.New("SV-TBL-OK-0012", "table.slug_checked", codes.SevOK, http.StatusOK)

	CodeValidation = codes.New("SV-TBL-ERR-0001", "table.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)

	// not found
	CodeTableNotFound = codes.New("SV-TBL-ERR-0010", "table.not_found", codes.SevNotFound, http.StatusNotFound)

	// conflicts
	CodeAlreadyPaused = codes.New("SV-TBL-ERR-0020", "table.already_paused", codes.SevConflict, http.StatusConflict)
	CodeAlreadyActive = codes.New("SV-TBL-ERR-0021", "table.already_active", codes.SevConflict, http.StatusConflict)

	// persistence
	// note-2 #42: the table link (slug).
	CodeSlugTaken = codes.New("SV-TBL-ERR-0022", "table.slug_taken", codes.SevConflict, http.StatusConflict)

	CodeBulkTooMany   = codes.New("SV-TBL-ERR-0002", "table.bulk_too_many", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBulkBadAction = codes.New("SV-TBL-ERR-0003", "table.bulk_bad_action", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBulkNothing   = codes.New("SV-TBL-ERR-0004", "table.bulk_nothing", codes.SevBodyValidation, http.StatusUnprocessableEntity)

	CodePersist = codes.New("SV-TBL-ERR-0040", "table.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"table.created":         "Table created.",
		"table.list":            "OK",
		"table.detail":          "OK",
		"table.updated":         "Table updated.",
		"table.deleted":         "Table deleted.",
		"table.paused":          "Table paused — guests can only call a waiter.",
		"table.resumed":         "Table is active again.",
		"table.menu_groups_set": "Menu groups updated for this table.",
		"table.qr":              "OK",
		"table.scan_recorded":   "OK",
		"table.scan_count":      "OK",
		"table.slug_checked":    "OK",
		"table.slug_taken":      "That table link is already taken. Try another.",
		"table.validation":      "Some fields need attention.",
		"table.not_found":       "We couldn't find that table.",
		"table.already_paused":  "That table is already paused.",
		"table.already_active":  "That table is already active.",
		"table.persist":         "Something went wrong with the table.",
		"table.bulk_done":       "Done.",
		"table.bulk_too_many":   "That is too many tables at once. Select up to 500.",
		"table.bulk_bad_action": "That bulk action is not supported.",
		"table.bulk_nothing":    "No tables to update.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"table.created", "table.list", "table.detail", "table.updated", "table.deleted",
		"table.paused", "table.resumed", "table.menu_groups_set", "table.qr", "table.scan_recorded",
		"table.scan_count", "table.validation", "table.not_found", "table.already_paused",
		"table.already_active", "table.persist", "table.slug_checked", "table.slug_taken",
		"table.bulk_done", "table.bulk_too_many", "table.bulk_bad_action", "table.bulk_nothing",
	}
}

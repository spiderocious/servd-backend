package exportjob

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Export-engine codes (SV-EXP-… namespace, note-01 #11). Export is async, so the happy path is a 202
// (queued); each failure branch has a distinct identity so a trace shows exactly which step broke.
var (
	CodeQueued = codes.New("SV-EXP-OK-0001", "export.queued", codes.SevOK, http.StatusAccepted)
	CodeDetail = codes.New("SV-EXP-OK-0002", "export.detail", codes.SevOK, http.StatusOK)
	CodeList   = codes.New("SV-EXP-OK-0003", "export.list", codes.SevOK, http.StatusOK)

	CodeBadKind     = codes.New("SV-EXP-ERR-0001", "export.bad_kind", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeUnknownProd = codes.New("SV-EXP-ERR-0002", "export.unknown_producer", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeNotFound    = codes.New("SV-EXP-ERR-0003", "export.not_found", codes.SevNotFound, http.StatusNotFound)
	CodeUnavailable = codes.New("SV-EXP-ERR-0004", "export.unavailable", codes.SevServerFault, http.StatusServiceUnavailable)
	CodePersist     = codes.New("SV-EXP-ERR-0005", "export.persist", codes.SevServerFault, http.StatusInternalServerError)
	CodeEnqueue     = codes.New("SV-EXP-ERR-0006", "export.enqueue", codes.SevServerFault, http.StatusInternalServerError)
	CodeRender      = codes.New("SV-EXP-ERR-0007", "export.render", codes.SevServerFault, http.StatusInternalServerError)
	CodeStore       = codes.New("SV-EXP-ERR-0008", "export.store", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"export.queued":           "We're preparing your file. It'll be ready shortly.",
		"export.detail":           "OK",
		"export.list":             "OK",
		"export.bad_kind":         "That export isn't available.",
		"export.unknown_producer": "That export isn't available.",
		"export.not_found":        "We couldn't find that export.",
		"export.unavailable":      "Export isn't available right now.",
		"export.persist":          "Couldn't record the export. Please try again.",
		"export.enqueue":          "Couldn't start the export. Please try again.",
		"export.render":           "Something went wrong building the file.",
		"export.store":            "Couldn't save the generated file.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

// RequiredMessageKeys lists the engine's message keys so a composition root can assert they resolve
// at boot (messages.MustHave).
func RequiredMessageKeys() []string {
	return []string{
		"export.queued", "export.detail", "export.list",
		"export.bad_kind", "export.unknown_producer", "export.not_found",
		"export.unavailable", "export.persist", "export.enqueue",
		"export.render", "export.store",
	}
}

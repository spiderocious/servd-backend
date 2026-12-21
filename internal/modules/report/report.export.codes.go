package report

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Report export codes (sprint-013, note-01 #11). SV-RPT-… namespace continues; export is async, so the
// happy path is a 202 (queued), and there are distinct identities for each failure branch so the trail
// shows exactly which step broke.
var (
	CodeExportQueued = codes.New("SV-RPT-OK-0010", "report.export_queued", codes.SevOK, http.StatusAccepted)
	CodeExportDetail = codes.New("SV-RPT-OK-0011", "report.export_detail", codes.SevOK, http.StatusOK)
	CodeExportList   = codes.New("SV-RPT-OK-0012", "report.export_list", codes.SevOK, http.StatusOK)

	CodeExportBadKind     = codes.New("SV-RPT-ERR-0010", "report.export_bad_kind", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeExportNotFound    = codes.New("SV-RPT-ERR-0011", "report.export_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeExportUnavailable = codes.New("SV-RPT-ERR-0012", "report.export_unavailable", codes.SevServerFault, http.StatusServiceUnavailable)
	CodeExportEnqueue     = codes.New("SV-RPT-ERR-0041", "report.export_enqueue", codes.SevServerFault, http.StatusInternalServerError)
	CodeExportRender      = codes.New("SV-RPT-ERR-0042", "report.export_render", codes.SevServerFault, http.StatusInternalServerError)
	CodeExportStore       = codes.New("SV-RPT-ERR-0043", "report.export_store", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"report.export_queued":      "We're preparing your PDF. It'll be ready shortly.",
		"report.export_detail":      "OK",
		"report.export_list":        "OK",
		"report.export_bad_kind":    "That report can't be exported.",
		"report.export_not_found":   "We couldn't find that export.",
		"report.export_unavailable": "Report export isn't available right now.",
		"report.export_enqueue":     "Couldn't start the export. Please try again.",
		"report.export_render":      "Something went wrong building the PDF.",
		"report.export_store":       "Couldn't save the generated PDF.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

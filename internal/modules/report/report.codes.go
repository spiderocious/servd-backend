package report

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Report module codes (RFC §10i, ui-detail §4.6). SV-RPT-… namespace. Read-only roll-ups; the only
// error branches are a bad range and persistence.
var (
	CodeSummary     = codes.New("SV-RPT-OK-0001", "report.summary", codes.SevOK, http.StatusOK)
	CodeSales       = codes.New("SV-RPT-OK-0002", "report.sales", codes.SevOK, http.StatusOK)
	CodePayments    = codes.New("SV-RPT-OK-0003", "report.payments", codes.SevOK, http.StatusOK)
	CodeWaiterCalls = codes.New("SV-RPT-OK-0004", "report.waiter_calls", codes.SevOK, http.StatusOK)
	// FLAG-21: itemized / per-entity / comparison reports.
	CodeSalesItems      = codes.New("SV-RPT-OK-0005", "report.sales_items", codes.SevOK, http.StatusOK)
	CodeWaiterBreakdown = codes.New("SV-RPT-OK-0006", "report.waiter_breakdown", codes.SevOK, http.StatusOK)
	CodeSummaryCompare  = codes.New("SV-RPT-OK-0007", "report.summary_compare", codes.SevOK, http.StatusOK)
	CodePaymentItems    = codes.New("SV-RPT-OK-0008", "report.payment_items", codes.SevOK, http.StatusOK) // #18 itemized payments
	CodePrepTime        = codes.New("SV-RPT-OK-0009", "report.prep_time", codes.SevOK, http.StatusOK)     // honest avg prep time

	CodeBadRange = codes.New("SV-RPT-ERR-0001", "report.bad_range", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodePersist  = codes.New("SV-RPT-ERR-0040", "report.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"report.summary":          "OK",
		"report.sales":            "OK",
		"report.payments":         "OK",
		"report.waiter_calls":     "OK",
		"report.sales_items":      "OK",
		"report.waiter_breakdown": "OK",
		"report.summary_compare":  "OK",
		"report.payment_items":    "OK",
		"report.prep_time":        "OK",
		"report.bad_range":        "The date range isn't valid.",
		"report.persist":          "Something went wrong building the report.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"report.summary", "report.sales", "report.payments", "report.waiter_calls",
		"report.sales_items", "report.waiter_breakdown", "report.summary_compare",
		"report.payment_items", "report.prep_time",
		"report.bad_range", "report.persist",
		// export (sprint-013, note-01 #11)
		"report.export_queued", "report.export_detail", "report.export_list",
		"report.export_bad_kind", "report.export_not_found", "report.export_unavailable",
		"report.export_enqueue", "report.export_render", "report.export_store",
	}
}

package report

import (
	"encoding/csv"
	"strconv"
	"strings"
	"time"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/exportjob"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type controller struct {
	svc       controllerService
	export    *exportjob.Service // shared async-export engine; report is the "report" producer
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

// PrincipalFunc pulls (businessID, branchScope, userID) off the gin context.
type PrincipalFunc func(c *gin.Context) (businessID, branchScope, userID string, ok bool)

func newController(svc controllerService, export *exportjob.Service, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, export: export, ru: ru, principal: pf}
}

func (ct *controller) biz(c *gin.Context) (uuid.UUID, bool) {
	bizS, _, _, authed := ct.principal(c)
	if !authed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, false
	}
	b, err := uuid.Parse(bizS)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, false
	}
	return b, true
}

// rangeFrom resolves the report window from query params. `range` is a shorthand (today|7d|30d|
// 90d|mtd); explicit `from`/`to` (RFC3339 or date) override it. Default: last 30 days.
func rangeFrom(c *gin.Context) Range {
	now := time.Now().UTC()
	// explicit from/to wins
	if fromS := c.Query("from"); fromS != "" {
		from := parseTime(fromS, now.AddDate(0, 0, -30))
		to := parseTime(c.Query("to"), now)
		return Range{From: from, To: to}
	}
	return RangeFromCode(strings.ToLower(c.Query("range")), now)
}

// rangeCodeFrom returns the normalized range shorthand the request names (for storing on an export
// job). Explicit from/to is not a shorthand, so it collapses to the default "30d" for the stored code.
func rangeCodeFrom(c *gin.Context) string {
	if c.Query("from") != "" {
		return "30d"
	}
	return NormalizeRangeCode(strings.ToLower(c.Query("range")))
}

func parseTime(s string, def time.Time) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC()
	}
	return def
}

// branchFrom reads an optional ?branch= filter.
func branchFrom(c *gin.Context) *uuid.UUID {
	b := strings.TrimSpace(c.Query("branch"))
	if b == "" {
		return nil
	}
	if id, err := uuid.Parse(b); err == nil {
		return &id
	}
	return nil
}

func (ct *controller) summary(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Summary(c.Request.Context(), biz, branchFrom(c), rangeFrom(c)))
}

func (ct *controller) sales(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Sales(c.Request.Context(), biz, branchFrom(c), rangeFrom(c)))
}

func (ct *controller) payments(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Payments(c.Request.Context(), biz, rangeFrom(c)))
}

// paymentItems is the itemized payments history (#18). Optional ?status= (successful|refunded|
// failed|partial|pending) and ?limit= (1–500, default 100); window via the shared range params.
func (ct *controller) paymentItems(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
	status := strings.ToLower(strings.TrimSpace(c.Query("status")))
	httpx.Result(ct.ru, c, ct.svc.PaymentItems(c.Request.Context(), biz, rangeFrom(c), status, limit))
}

func (ct *controller) waiterCalls(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.WaiterCalls(c.Request.Context(), biz, branchFrom(c), rangeFrom(c)))
}

func (ct *controller) prepTime(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.PrepTime(c.Request.Context(), biz, branchFrom(c), rangeFrom(c)))
}

// topN reads an optional ?top= cap on the per-item list (0/absent/invalid = no cap).
func topN(c *gin.Context) int {
	n, err := strconv.Atoi(strings.TrimSpace(c.Query("top")))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (ct *controller) salesItems(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SalesByItem(c.Request.Context(), biz, branchFrom(c), rangeFrom(c), topN(c)))
}

func (ct *controller) waiterCallsBreakdown(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.WaiterCallsBreakdown(c.Request.Context(), biz, branchFrom(c), rangeFrom(c)))
}

// --- CSV export (#20) ---
//
// The "Download CSV" affordances on the sales + payments report screens. Each export reuses the same
// format-agnostic service result as the JSON endpoint and renders it as text/csv in the controller
// (the only layer that may touch the response). On a service failure we fall back to the normal
// code-system JSON envelope, so an error still carries its SV-… identity; success streams the file
// with a Content-Disposition so the browser saves it. Amounts are written as major-unit decimals
// with a separate currency column (never floats in storage — this is display only, at the edge).

// writeCSV sends rows as an attachment. A write error mid-stream can't be turned back into a clean
// JSON error (headers are already sent), so it's swallowed; the client sees a truncated download,
// which is the standard outcome for a streamed export.
func writeCSV(c *gin.Context, filename string, header []string, rows [][]string) {
	c.Header("Content-Disposition", `attachment; filename="`+filename+`"`)
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Status(200)
	w := csv.NewWriter(c.Writer)
	_ = w.Write(header)
	safe := make([][]string, len(rows))
	for i, r := range rows {
		safe[i] = make([]string, len(r))
		for j, cell := range r {
			safe[i][j] = csvSafe(cell)
		}
	}
	_ = w.WriteAll(safe)
	w.Flush()
}

// csvSafe stops spreadsheet formula injection (QA RP-28): a dish or guest named =HYPERLINK(...) would run
// as a formula when the owner opens the CSV in Excel/Sheets, even inside quotes. Cells that begin with a
// formula trigger (= + - @ tab CR) get a leading apostrophe, the standard neutraliser. Plain numbers
// (including negative ones such as -500) are left alone.
func csvSafe(cell string) string {
	if cell == "" {
		return cell
	}
	switch cell[0] {
	case '=', '+', '-', '@', '\t', '\r':
		if _, err := strconv.ParseFloat(cell, 64); err == nil {
			return cell
		}
		return "'" + cell
	}
	return cell
}

func (ct *controller) salesItemsExport(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	res := ct.svc.SalesByItem(c.Request.Context(), biz, branchFrom(c), rangeFrom(c), 0)
	if !res.IsOk() {
		httpx.Result(ct.ru, c, res) // error → normal JSON envelope with the SV-… code
		return
	}
	header, rows := salesItemsCSV(res.Value())
	writeCSV(c, "sales-by-item.csv", header, rows)
}

// salesItemsCSV builds the per-item sales CSV header + rows (pure; no gin, so it is unit-tested).
func salesItemsCSV(v ItemSalesView) ([]string, [][]string) {
	rows := make([][]string, 0, len(v.Items))
	for _, it := range v.Items {
		rows = append(rows, []string{
			it.Name, strval(it.CategoryName), strconv.FormatInt(it.Qty, 10), strconv.FormatInt(it.Orders, 10),
			strconv.FormatFloat(it.Gross.Major(), 'f', -1, 64),
			strconv.FormatFloat(it.Refund.Major(), 'f', -1, 64), // #19
			strconv.FormatFloat(it.Net.Major(), 'f', -1, 64),    // #19
			string(it.Gross.Currency()),
		})
	}
	return []string{"Item", "Category", "Qty", "Orders", "Gross", "Refund", "Net", "Currency"}, rows
}

func (ct *controller) paymentItemsExport(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
	status := strings.ToLower(strings.TrimSpace(c.Query("status")))
	res := ct.svc.PaymentItems(c.Request.Context(), biz, rangeFrom(c), status, limit)
	if !res.IsOk() {
		httpx.Result(ct.ru, c, res)
		return
	}
	header, rows := paymentItemsCSV(res.Value())
	writeCSV(c, "payments.csv", header, rows)
}

// paymentItemsCSV builds the payments CSV header + rows (pure; no gin). MethodLabel carries whatever
// detail is real (plain method+channel today; card last-4 / bank after #18), never fabricated.
func paymentItemsCSV(items []PaymentItemView) ([]string, [][]string) {
	rows := make([][]string, 0, len(items))
	for _, p := range items {
		rows = append(rows, []string{
			p.CreatedAt, p.Ref, strval(p.OrderRef), p.MethodLabel, p.Provider,
			strconv.FormatFloat(p.Amount.Major(), 'f', -1, 64),
			strconv.FormatFloat(p.Fee.Major(), 'f', -1, 64), string(p.Amount.Currency()), p.Status,
		})
	}
	return []string{"Time", "Reference", "Order", "Method", "Provider", "Amount", "Fee", "Currency", "Status"}, rows
}

// strval renders a nullable string column as a plain cell ("" for null).
func strval(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (ct *controller) summaryCompare(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SummaryCompare(c.Request.Context(), biz, branchFrom(c), rangeFrom(c)))
}

// --- PDF export (sprint-013, note-01 #11) -----------------------------------------------------

// bizUser resolves both the tenant and the requesting user (export jobs record who asked).
func (ct *controller) bizUser(c *gin.Context) (biz, user uuid.UUID, ok bool) {
	bizS, _, userS, authed := ct.principal(c)
	if !authed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, uuid.UUID{}, false
	}
	b, err := uuid.Parse(bizS)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, uuid.UUID{}, false
	}
	u, err := uuid.Parse(userS)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, uuid.UUID{}, false
	}
	return b, u, true
}

// requestExport enqueues a PDF export for a report+range via the shared export engine (report is the
// "report" producer; the range is carried as the producer's params JSON). kind is a path segment.
// Returns 202 with the job (poll …/exports/:id for the download URL).
func (ct *controller) requestExport(kind string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if ct.export == nil {
			ct.ru.FailCode(c, exportjob.CodeUnavailable)
			return
		}
		biz, user, ok := ct.bizUser(c)
		if !ok {
			return
		}
		params := EncodeParams(rangeCodeFrom(c))
		httpx.Result(ct.ru, c, ct.export.RequestExport(c.Request.Context(), biz, user, ProducerKey, kind, params))
	}
}

// getExport polls one export job (tenant-scoped).
func (ct *controller) getExport(c *gin.Context) {
	if ct.export == nil {
		ct.ru.FailCode(c, exportjob.CodeUnavailable)
		return
	}
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.export.GetExport(c.Request.Context(), biz, c.Param("id")))
}

// cancelExport aborts a queued/processing export (tenant-scoped, idempotent).
func (ct *controller) cancelExport(c *gin.Context) {
	if ct.export == nil {
		ct.ru.FailCode(c, exportjob.CodeUnavailable)
		return
	}
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.export.CancelExport(c.Request.Context(), biz, c.Param("id")))
}

// listExports returns the business's recent report exports (?limit=1–50, default 20).
func (ct *controller) listExports(c *gin.Context) {
	if ct.export == nil {
		ct.ru.FailCode(c, exportjob.CodeUnavailable)
		return
	}
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
	httpx.Result(ct.ru, c, ct.export.ListExports(c.Request.Context(), biz, ProducerKey, limit))
}

// validRange refuses a malformed ?from / ?to with a coded 422 instead of silently reporting the last 30
// days (QA, sprint 022: a garbage date used to return a "successful" report for the wrong window).
func (ct *controller) validRange(c *gin.Context) {
	for _, k := range []string{"from", "to"} {
		v := strings.TrimSpace(c.Query(k))
		if v == "" {
			continue
		}
		if _, err := time.Parse(time.RFC3339, v); err == nil {
			continue
		}
		if _, err := time.Parse("2006-01-02", v); err == nil {
			continue
		}
		ct.ru.FailCode(c, CodeBadRange)
		c.Abort()
		return
	}
	c.Next()
}

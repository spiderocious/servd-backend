package report

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"servd/backend/internal/platform/exportjob"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/pdf"

	"github.com/google/uuid"
)

// reportRenderer is the report module's exportjob.Renderer: the "report" producer. It owns ONLY the
// report-specific render logic — turning a report read into a pdf.ReportData and rendering the PDF.
// The async machinery (job row, status, queue, store, presign, email, poll) lives once in
// internal/platform/exportjob; this type plugs into it. Registered at the composition root:
//
//	engine.Register(report.ProducerKey, report.NewRenderer(reportSvc))
type reportRenderer struct {
	svc *service
	now func() time.Time
}

// ProducerKey is the registry key the report renderer registers under.
const ProducerKey = "report"

// NewRenderer builds the report producer over the report read service.
func NewRenderer(svc *service) exportjob.Renderer {
	return &reportRenderer{svc: svc, now: time.Now}
}

// reportParams is the report producer's render inputs (the opaque `params` JSON on the job row).
type reportParams struct {
	Range string `json:"range"` // report window code: today|7d|30d|90d|mtd
}

// ValidKind reports whether k is a report kind this producer can render.
func (r *reportRenderer) ValidKind(k string) bool { return pdf.ReportKind(k).Valid() }

// Title is the human report name (shown in the ready email + job view).
func (r *reportRenderer) Title(k string) string { return pdf.ReportKind(k).Title() }

// Render turns the job into a report PDF. The engine has already resolved the business name onto the
// Job; the range comes from the job's params.
func (r *reportRenderer) Render(ctx context.Context, job exportjob.Job) (exportjob.Artifact, error) {
	var p reportParams
	if job.Params != "" {
		_ = json.Unmarshal([]byte(job.Params), &p) // empty/default range is fine (NormalizeRangeCode handles it)
	}
	kind := pdf.ReportKind(job.Kind)
	data, err := r.buildReportData(ctx, job.BusinessID, job.BusinessName, kind, p.Range)
	if err != nil {
		return exportjob.Artifact{}, err
	}
	if err := report(ctx, job, exportjob.StageProcessing); err != nil { // data retrieved
		return exportjob.Artifact{}, err
	}
	if err := report(ctx, job, exportjob.StageGenerating); err != nil {
		return exportjob.Artifact{}, err
	}
	doc, err := pdf.Build(kind, data)
	if err != nil {
		return exportjob.Artifact{}, fmt.Errorf("render %s: %w", kind, err)
	}
	return exportjob.Artifact{
		Bytes:       doc,
		ContentType: "application/pdf",
		Filename:    exportFilename(kind, NormalizeRangeCode(strings.ToLower(p.Range))),
	}, nil
}

// EncodeParams builds the params JSON for a report export request (used by the controller).
func EncodeParams(rangeCode string) string {
	b, _ := json.Marshal(reportParams{Range: NormalizeRangeCode(strings.ToLower(rangeCode))})
	return string(b)
}

func exportFilename(kind pdf.ReportKind, rangeCode string) string {
	name := strings.ReplaceAll(strings.ToLower(kind.Title()), " ", "-")
	if rangeCode == "" {
		return name + ".pdf"
	}
	return name + "-" + rangeCode + ".pdf"
}

// --- report-specific data assembly ------------------------------------------------------------

func (r *reportRenderer) buildReportData(ctx context.Context, businessID uuid.UUID, businessName string, kind pdf.ReportKind, rangeCode string) (pdf.ReportData, error) {
	now := r.now
	if now == nil {
		now = time.Now
	}
	rng := RangeFromCode(rangeCode, now().UTC())

	base := pdf.ReportData{
		BusinessName: "Servd", // honest fallback if the name didn't resolve
		RangeLabel:   RangeLabel(rangeCode, rng),
		GeneratedAt:  now().UTC(),
	}
	if businessName != "" {
		base.BusinessName = businessName
	}

	s := r.svc
	switch kind {
	case pdf.KindSummary:
		return s.dataSummary(ctx, businessID, rng, base)
	case pdf.KindItemSales:
		return s.dataItemSales(ctx, businessID, rng, base)
	case pdf.KindPayments:
		return s.dataPayments(ctx, businessID, rng, base)
	case pdf.KindWaiterCalls:
		return s.dataWaiterCalls(ctx, businessID, rng, base)
	case pdf.KindPrepTime:
		return s.dataPrepTime(ctx, businessID, rng, base)
	default:
		return base, fmt.Errorf("unknown report kind %q", kind)
	}
}

func (s *service) dataSummary(ctx context.Context, businessID uuid.UUID, rng Range, d pdf.ReportData) (pdf.ReportData, error) {
	res := s.Summary(ctx, businessID, nil, rng)
	if !res.IsOk() {
		return d, fmt.Errorf("summary: %s", res.Failure().Code.Identity)
	}
	v := res.Value()
	if v.Orders == 0 && v.Gross.IsZero() {
		return d, nil // empty → designed empty page
	}
	d.Stats = []pdf.KV{
		{Label: "Gross sales", Value: fmtMoney(v.Gross)},
		{Label: "Net kept", Value: fmtMoney(v.Net)},
		{Label: "Orders", Value: strconv.FormatInt(v.Orders, 10)},
		{Label: "Paid orders", Value: strconv.FormatInt(v.PaidOrders, 10)},
		{Label: "Tax", Value: fmtMoney(v.Tax)},
		{Label: "Refunds", Value: fmtMoney(v.Refunds)},
	}
	return d, nil
}

func (s *service) dataItemSales(ctx context.Context, businessID uuid.UUID, rng Range, d pdf.ReportData) (pdf.ReportData, error) {
	res := s.SalesByItem(ctx, businessID, nil, rng, 0)
	if !res.IsOk() {
		return d, fmt.Errorf("item sales: %s", res.Failure().Code.Identity)
	}
	v := res.Value()
	if len(v.Items) == 0 {
		return d, nil
	}
	tbl := pdf.Table{
		Title:   "Items by revenue",
		Columns: []string{"Item", "Qty", "Orders", "Gross", "Net"},
		Aligns:  []bool{false, true, true, true, true},
	}
	var totalQty, totalOrders int64
	totalGross := money.New(0, s.currency)
	totalNet := money.New(0, s.currency)
	for _, it := range v.Items {
		tbl.Rows = append(tbl.Rows, pdf.Row{Cells: []string{
			it.Name, strconv.FormatInt(it.Qty, 10), strconv.FormatInt(it.Orders, 10),
			fmtMoney(it.Gross), fmtMoney(it.Net),
		}})
		totalQty += it.Qty
		totalOrders += it.Orders
		totalGross = totalGross.Add(it.Gross)
		totalNet = totalNet.Add(it.Net)
	}
	tbl.Totals = []string{"Total", strconv.FormatInt(totalQty, 10), strconv.FormatInt(totalOrders, 10), fmtMoney(totalGross), fmtMoney(totalNet)}
	d.Tables = []pdf.Table{tbl}
	return d, nil
}

func (s *service) dataPayments(ctx context.Context, businessID uuid.UUID, rng Range, d pdf.ReportData) (pdf.ReportData, error) {
	res := s.PaymentItems(ctx, businessID, rng, "", 1000)
	if !res.IsOk() {
		return d, fmt.Errorf("payments: %s", res.Failure().Code.Identity)
	}
	items := res.Value()
	if len(items) == 0 {
		return d, nil
	}
	tbl := pdf.Table{
		Title:   "Payments",
		Columns: []string{"Reference", "Order", "Method", "Status", "Amount", "Fee"},
		Aligns:  []bool{false, false, false, false, true, true},
	}
	totalAmount := money.New(0, s.currency)
	totalFee := money.New(0, s.currency)
	for _, it := range items {
		order := "—"
		if it.OrderRef != nil {
			order = *it.OrderRef
		}
		tbl.Rows = append(tbl.Rows, pdf.Row{Cells: []string{
			it.Ref, order, it.MethodLabel, titleCase(it.Status), fmtMoney(it.Amount), fmtMoney(it.Fee),
		}})
		totalAmount = totalAmount.Add(it.Amount)
		totalFee = totalFee.Add(it.Fee)
	}
	tbl.Totals = []string{"Total", "", "", "", fmtMoney(totalAmount), fmtMoney(totalFee)}
	d.Tables = []pdf.Table{tbl}
	return d, nil
}

func (s *service) dataWaiterCalls(ctx context.Context, businessID uuid.UUID, rng Range, d pdf.ReportData) (pdf.ReportData, error) {
	res := s.WaiterCalls(ctx, businessID, nil, rng)
	if !res.IsOk() {
		return d, fmt.Errorf("waiter calls: %s", res.Failure().Code.Identity)
	}
	v := res.Value()
	if v.Calls == 0 {
		return d, nil
	}
	d.Stats = []pdf.KV{
		{Label: "Total calls", Value: strconv.FormatInt(v.Calls, 10)},
		{Label: "Completed", Value: strconv.FormatInt(v.Completed, 10)},
		{Label: "Cancelled", Value: strconv.FormatInt(v.Cancelled, 10)},
		{Label: "Avg response", Value: fmtSecs(v.AvgResponseSecs)},
		{Label: "Within 2 min", Value: strconv.FormatInt(v.WithinTwoMin, 10)},
		{Label: "Within 2 min %", Value: fmt.Sprintf("%.0f%%", v.WithinTwoMinPct)},
	}
	return d, nil
}

func (s *service) dataPrepTime(ctx context.Context, businessID uuid.UUID, rng Range, d pdf.ReportData) (pdf.ReportData, error) {
	res := s.PrepTime(ctx, businessID, nil, rng)
	if !res.IsOk() {
		return d, fmt.Errorf("prep time: %s", res.Failure().Code.Identity)
	}
	v := res.Value()
	if v.ReadyTickets == 0 {
		return d, nil
	}
	d.Stats = []pdf.KV{
		{Label: "Avg prep time", Value: fmtSecs(v.AvgPrepSeconds)},
		{Label: "Tickets measured", Value: strconv.FormatInt(v.ReadyTickets, 10)},
	}
	return d, nil
}

// --- small formatters -------------------------------------------------------------------------

// fmtMoney renders Money as a grouped, symbol-prefixed display string (e.g. "₦4,500.00"). Uses the
// money value object (no floats for arithmetic); only the final display derives major units.
func fmtMoney(m money.Money) string {
	minor := m.Amount()
	neg := minor < 0
	if neg {
		minor = -minor
	}
	decimals := m.Currency().Decimals()
	div := int64(1)
	for i := 0; i < decimals; i++ {
		div *= 10
	}
	whole := minor / div
	frac := minor % div
	out := groupThousands(whole)
	if decimals > 0 {
		out += "." + leftPad(strconv.FormatInt(frac, 10), decimals)
	}
	sym := currencySymbol(string(m.Currency()))
	if neg {
		return "-" + sym + out
	}
	return sym + out
}

func currencySymbol(code string) string {
	switch code {
	case "NGN":
		return "₦"
	case "USD":
		return "$"
	case "GBP":
		return "£"
	case "EUR":
		return "€"
	default:
		return code + " "
	}
}

func groupThousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		b.WriteString(s[i : i+3])
		if i+3 < len(s) {
			b.WriteByte(',')
		}
	}
	return b.String()
}

func leftPad(s string, width int) string {
	for len(s) < width {
		s = "0" + s
	}
	return s
}

// titleCase upper-cases the first letter of a lowercase status label ("refunded" → "Refunded").
func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// fmtSecs renders a seconds average as "m:ss min" (or "s s" under a minute).
func fmtSecs(secs float64) string {
	total := int(secs + 0.5)
	if total < 60 {
		return strconv.Itoa(total) + " s"
	}
	return fmt.Sprintf("%d:%02d min", total/60, total%60)
}

// report announces a stage if the engine supplied a reporter; ErrCancelled aborts the render.
func report(ctx context.Context, job exportjob.Job, stage exportjob.Stage) error {
	if job.Report == nil {
		return nil
	}
	return job.Report(ctx, stage)
}

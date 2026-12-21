package report

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/pdf"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// --- seams the export flow depends on (all behind interfaces, mocks in platform/providers) --------

// ExportEnqueuer pushes an export job onto the work queue (the worker pops it). *queue.Queue satisfies
// it (same seam shape as aisnap.Enqueuer).
type ExportEnqueuer interface {
	Push(ctx context.Context, payload any) error
}

// ExportMailer sends the "your report is ready" email. providers.Emailer satisfies it.
type ExportMailer interface {
	SendEmail(ctx context.Context, msg providers.Email) error
}

// userLookup resolves a requester's email for the ready-notification. Optional — nil skips the email.
type userLookup func(ctx context.Context, userID uuid.UUID) (email string, ok bool)

// exportDeps are the request-and-worker-time seams for the export feature, attached to the service by
// the module when the platform provides them (storage + queue). Request-time only needs the queue +
// repo; the worker needs storage + mailer too.
type exportDeps struct {
	queue   ExportEnqueuer
	storage providers.BlobStorage
	mailer  ExportMailer
	lookup  userLookup
	baseURL string // owner app base, for a human link in the email (download_url is the real file)
	now     func() time.Time
}

// ExportJob is the queue payload CreateJob pushes and the worker pops.
type ExportJob struct {
	JobID      string `json:"jobId"`
	BusinessID string `json:"businessId"`
	RequestedBy string `json:"requestedBy"`
	ReportKind string `json:"reportKind"`
	RangeCode  string `json:"rangeCode"`
}

// ExportJobView is the poll/list wire shape.
type ExportJobView struct {
	ID          string  `json:"id"`
	ReportKind  string  `json:"reportKind"`
	ReportTitle string  `json:"reportTitle"`
	RangeCode   string  `json:"rangeCode"`
	Status      string  `json:"status"` // queued | processing | ready | failed
	DownloadURL *string `json:"downloadUrl"`
	ErrorCode   *string `json:"errorCode"`
	RequestedAt string  `json:"requestedAt"`
	CompletedAt *string `json:"completedAt"`
}

func toExportJobView(j db.ReportExportJob) ExportJobView {
	v := ExportJobView{
		ID:          j.ID.String(),
		ReportKind:  j.ReportKind,
		ReportTitle: pdf.ReportKind(j.ReportKind).Title(),
		RangeCode:   j.RangeCode,
		Status:      j.Status,
		RequestedAt: j.RequestedAt.UTC().Format(time.RFC3339),
	}
	if j.DownloadUrl != nil {
		v.DownloadURL = j.DownloadUrl
	}
	if j.ErrorCode != nil {
		v.ErrorCode = j.ErrorCode
	}
	if j.CompletedAt != nil {
		s := j.CompletedAt.UTC().Format(time.RFC3339)
		v.CompletedAt = &s
	}
	return v
}

// --- request-time: enqueue --------------------------------------------------------------------

// RequestExport records an export job (status 'queued'), pushes it onto the work queue, and returns the
// job view (202). The worker renders + stores + emails. Validates the report kind + normalises the
// range code so a stored row is always one of the fixed set.
func (s *service) RequestExport(ctx context.Context, businessID, requestedBy uuid.UUID, kind, rangeCode string) httpx.ServiceResult[ExportJobView] {
	if s.export.queue == nil {
		return httpx.Err[ExportJobView](httpx.NewFailure(CodeExportUnavailable))
	}
	k := pdf.ReportKind(kind)
	if !k.Valid() {
		return httpx.Err[ExportJobView](httpx.NewFailure(CodeExportBadKind).WithDiagnostic("kind=" + kind))
	}
	code := NormalizeRangeCode(strings.ToLower(rangeCode))

	row, err := s.exportRepo.Create(ctx, businessID, requestedBy, string(k), code)
	if err != nil {
		return persist[ExportJobView]("create export job", err)
	}

	job := ExportJob{
		JobID:       row.ID.String(),
		BusinessID:  businessID.String(),
		RequestedBy: requestedBy.String(),
		ReportKind:  string(k),
		RangeCode:   code,
	}
	if err := s.export.queue.Push(ctx, job); err != nil {
		// The row stays 'queued'; a requeue/retry can pick it up, but surface the failure now.
		return httpx.Err[ExportJobView](httpx.NewFailure(CodeExportEnqueue).WithDiagnostic(err.Error()))
	}
	return httpx.Ok(toExportJobView(row), CodeExportQueued)
}

// GetExport returns one export job (tenant-scoped; a cross-tenant id yields no row → not found).
func (s *service) GetExport(ctx context.Context, businessID uuid.UUID, id string) httpx.ServiceResult[ExportJobView] {
	jobID, err := uuid.Parse(id)
	if err != nil {
		return httpx.Err[ExportJobView](httpx.NewFailure(CodeExportNotFound))
	}
	row, err := s.exportRepo.Get(ctx, jobID, businessID)
	if err != nil {
		return httpx.Err[ExportJobView](httpx.NewFailure(CodeExportNotFound))
	}
	return httpx.Ok(toExportJobView(row), CodeExportDetail)
}

// ListExports returns a business's recent export jobs, newest first.
func (s *service) ListExports(ctx context.Context, businessID uuid.UUID, limit int) httpx.ServiceResult[[]ExportJobView] {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	rows, err := s.exportRepo.List(ctx, businessID, int32(limit))
	if err != nil {
		return persist[[]ExportJobView]("list export jobs", err)
	}
	out := make([]ExportJobView, 0, len(rows))
	for _, r := range rows {
		out = append(out, toExportJobView(r))
	}
	return httpx.Ok(out, CodeExportList)
}

// --- worker-time: render ----------------------------------------------------------------------

// RunExport is the worker consumer: it renders the report PDF, stores it in R2, flips the row to
// 'ready' with a download URL, and emails the requester. Any failure flips the row to 'failed'. It
// returns an error only for retriable infrastructure faults (so the worker can log/retry); a data
// problem is recorded on the row and returns nil.
func (s *service) RunExport(ctx context.Context, job ExportJob) error {
	jobID, err := uuid.Parse(job.JobID)
	if err != nil {
		return fmt.Errorf("export: bad job id %q: %w", job.JobID, err)
	}
	businessID, err := uuid.Parse(job.BusinessID)
	if err != nil {
		return fmt.Errorf("export: bad business id: %w", err)
	}
	if s.export.storage == nil {
		return fmt.Errorf("export: storage not configured")
	}

	_ = s.exportRepo.MarkProcessing(ctx, jobID)

	kind := pdf.ReportKind(job.ReportKind)
	data, derr := s.buildReportData(ctx, businessID, kind, job.RangeCode)
	if derr != nil {
		s.failExport(ctx, jobID, CodePersist.Identity)
		return fmt.Errorf("export: build data: %w", derr)
	}

	bytes, perr := pdf.Build(kind, data)
	if perr != nil {
		s.failExport(ctx, jobID, CodeExportRender.Identity)
		return fmt.Errorf("export: render: %w", perr)
	}

	ref := fmt.Sprintf("exports/%s/%s.pdf", businessID.String(), jobID.String())
	if err := s.export.storage.PutObject(ctx, ref, "application/pdf", bytes); err != nil {
		s.failExport(ctx, jobID, CodeExportStore.Identity)
		return fmt.Errorf("export: store: %w", err)
	}
	url, err := s.export.storage.PresignDownload(ctx, ref, 7*24*time.Hour)
	if err != nil {
		s.failExport(ctx, jobID, CodeExportStore.Identity)
		return fmt.Errorf("export: presign: %w", err)
	}

	if err := s.exportRepo.MarkReady(ctx, jobID, ref, url); err != nil {
		return fmt.Errorf("export: mark ready: %w", err)
	}

	s.emailReady(ctx, job, kind, url)
	return nil
}

func (s *service) failExport(ctx context.Context, jobID uuid.UUID, code string) {
	_ = s.exportRepo.MarkFailed(ctx, jobID, code)
}

// emailReady sends the owner a "your report is ready" email with the download link. Best-effort — a
// send failure does not fail the job (the row is already 'ready'; the owner also sees it on poll).
func (s *service) emailReady(ctx context.Context, job ExportJob, kind pdf.ReportKind, url string) {
	if s.export.mailer == nil || s.export.lookup == nil {
		return
	}
	userID, err := uuid.Parse(job.RequestedBy)
	if err != nil {
		return
	}
	email, ok := s.export.lookup(ctx, userID)
	if !ok || email == "" {
		return
	}
	subject := kind.Title() + " report is ready"
	_ = s.export.mailer.SendEmail(ctx, providers.Email{
		To:      []string{email},
		Subject: subject,
		HTML:    exportReadyHTML(kind.Title(), url),
		Text:    fmt.Sprintf("Your %s report is ready. Download it here: %s", kind.Title(), url),
	})
}

// --- mapping: report views → pdf.ReportData ---------------------------------------------------

func (s *service) buildReportData(ctx context.Context, businessID uuid.UUID, kind pdf.ReportKind, rangeCode string) (pdf.ReportData, error) {
	now := s.export.now
	if now == nil {
		now = time.Now
	}
	rng := RangeFromCode(rangeCode, now().UTC())

	base := pdf.ReportData{
		BusinessName: "Servd", // overwritten below if we have a name; kept honest otherwise
		RangeLabel:   RangeLabel(rangeCode, rng),
		GeneratedAt:  now().UTC(),
	}
	if name, ok := s.businessName(ctx, businessID); ok {
		base.BusinessName = name
	}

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

// fmtSecs renders a seconds average as "m:ss" (or "s s" under a minute).
func fmtSecs(secs float64) string {
	total := int(secs + 0.5)
	if total < 60 {
		return strconv.Itoa(total) + " s"
	}
	return fmt.Sprintf("%d:%02d min", total/60, total%60)
}

// exportReadyHTML is the "your report is ready" email body — same clean, dependency-free inline-HTML
// style as the OTP email template.
func exportReadyHTML(title, url string) string {
	return fmt.Sprintf(`<!doctype html>
<html>
  <body style="margin:0;padding:0;background:#f6f7f9;font-family:-apple-system,Segoe UI,Roboto,Helvetica,Arial,sans-serif;">
    <table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:#f6f7f9;padding:32px 0;">
      <tr><td align="center">
        <table role="presentation" width="440" cellpadding="0" cellspacing="0" style="background:#ffffff;border-radius:12px;padding:32px;max-width:440px;">
          <tr><td style="font-size:18px;font-weight:600;color:#111827;padding-bottom:8px;">Your %s report is ready</td></tr>
          <tr><td style="font-size:14px;color:#6b7280;line-height:20px;padding-bottom:24px;">We've generated your report as a PDF. The link stays valid for 7 days.</td></tr>
          <tr><td align="center" style="padding:8px 0 24px;">
            <a href="%s" style="display:inline-block;background:#1e3a8a;color:#ffffff;text-decoration:none;font-size:15px;font-weight:600;border-radius:10px;padding:12px 24px;">Download report</a>
          </td></tr>
          <tr><td style="font-size:12px;color:#9ca3af;line-height:18px;">If the button doesn't work, copy this link into your browser:<br>%s</td></tr>
        </table>
      </td></tr>
    </table>
  </body>
</html>`, title, url, url)
}

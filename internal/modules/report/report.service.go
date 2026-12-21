package report

import (
	"context"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

type service struct {
	repo     Repository
	currency money.Currency

	// export feature seams (attached by the module via WithExport when the platform provides them).
	exportRepo ExportRepository
	export     exportDeps
	nameOf     func(ctx context.Context, businessID uuid.UUID) (string, bool)
}

func NewService(repo Repository, currency string) *service {
	cur := money.Currency(currency)
	if currency == "" {
		cur = money.NGN
	}
	return &service{repo: repo, currency: cur}
}

// WithExport attaches the async PDF-export seams (job repo, queue, storage, mailer, requester lookup,
// business-name lookup). Request-time needs the repo + queue; the worker also needs storage + mailer.
// Any nil seam degrades gracefully: no queue → RequestExport returns "unavailable".
func (s *service) WithExport(repo ExportRepository, deps exportDeps, nameOf func(context.Context, uuid.UUID) (string, bool)) *service {
	s.exportRepo = repo
	s.export = deps
	s.nameOf = nameOf
	return s
}

// businessName resolves a business's display name for the PDF header (best-effort; honest fallback).
func (s *service) businessName(ctx context.Context, businessID uuid.UUID) (string, bool) {
	if s.nameOf == nil {
		return "", false
	}
	return s.nameOf(ctx, businessID)
}

func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

func badRange[T any]() httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodeBadRange))
}

// valid rejects an inverted or empty window (from must be strictly before to).
func (r Range) valid() bool { return r.From.Before(r.To) }

func (s *service) Summary(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[SummaryView] {
	if !rng.valid() {
		return badRange[SummaryView]()
	}
	row, err := s.repo.OrderSummary(ctx, businessID, branchID, rng)
	if err != nil {
		return persist[SummaryView]("order summary", err)
	}
	refunded, err := s.repo.RefundsTotal(ctx, businessID, branchID, rng) // #19
	if err != nil {
		return persist[SummaryView]("refunds total", err)
	}
	return httpx.Ok(toSummary(row, refunded, s.currency, rng), CodeSummary)
}

func (s *service) Sales(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[[]SalesPoint] {
	if !rng.valid() {
		return badRange[[]SalesPoint]()
	}
	rows, err := s.repo.SalesByDay(ctx, businessID, branchID, rng)
	if err != nil {
		return persist[[]SalesPoint]("sales by day", err)
	}
	out := make([]SalesPoint, 0, len(rows))
	for _, r := range rows {
		out = append(out, toSalesPoint(r, s.currency))
	}
	return httpx.Ok(out, CodeSales)
}

func (s *service) Payments(ctx context.Context, businessID uuid.UUID, rng Range) httpx.ServiceResult[[]PaymentSlice] {
	if !rng.valid() {
		return badRange[[]PaymentSlice]()
	}
	rows, err := s.repo.PaymentsByMethod(ctx, businessID, rng)
	if err != nil {
		return persist[[]PaymentSlice]("payments by method", err)
	}
	out := make([]PaymentSlice, 0, len(rows))
	for _, r := range rows {
		out = append(out, toPaymentSlice(r, s.currency))
	}
	return httpx.Ok(out, CodePayments)
}

// validPaymentStatuses are the stored payment statuses the itemized list may filter by.
var validPaymentStatuses = map[string]bool{
	"successful": true, "refunded": true, "failed": true, "partial": true, "pending": true,
}

const (
	paymentItemsDefaultLimit = 100
	paymentItemsMaxLimit     = 500
)

// PaymentItems is the owner's itemized payments history (#18): one row per payment over the window,
// newest first. `status` optionally narrows to one stored status (""=all); an unknown status is a
// bad-range style rejection rather than a silent empty list. `limit` is clamped to [1, 500] with a
// default of 100.
func (s *service) PaymentItems(ctx context.Context, businessID uuid.UUID, rng Range, status string, limit int) httpx.ServiceResult[[]PaymentItemView] {
	if !rng.valid() {
		return badRange[[]PaymentItemView]()
	}
	var statusPtr *string
	if status != "" {
		if !validPaymentStatuses[status] {
			return httpx.Err[[]PaymentItemView](httpx.NewFailure(CodeBadRange).WithDiagnostic("unknown payment status: " + status))
		}
		statusPtr = &status
	}
	if limit <= 0 {
		limit = paymentItemsDefaultLimit
	}
	if limit > paymentItemsMaxLimit {
		limit = paymentItemsMaxLimit
	}
	rows, err := s.repo.PaymentItems(ctx, businessID, rng, statusPtr, int32(limit))
	if err != nil {
		return persist[[]PaymentItemView]("payment items", err)
	}
	out := make([]PaymentItemView, 0, len(rows))
	for _, r := range rows {
		out = append(out, toPaymentItem(r, s.currency))
	}
	return httpx.Ok(out, CodePaymentItems)
}

func (s *service) WaiterCalls(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[WaiterCallsView] {
	if !rng.valid() {
		return badRange[WaiterCallsView]()
	}
	row, err := s.repo.WaiterCalls(ctx, businessID, branchID, rng)
	if err != nil {
		return persist[WaiterCallsView]("waiter calls", err)
	}
	return httpx.Ok(toWaiterCalls(row, rng), CodeWaiterCalls)
}

// PrepTime is the honest average kitchen prep time over the window (seconds from started_at to
// ready_at), with the ready-ticket sample size the average was computed from.
func (s *service) PrepTime(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[PrepTimeView] {
	if !rng.valid() {
		return badRange[PrepTimeView]()
	}
	row, err := s.repo.PrepTime(ctx, businessID, branchID, rng)
	if err != nil {
		return persist[PrepTimeView]("prep time", err)
	}
	return httpx.Ok(toPrepTime(row, rng), CodePrepTime)
}

// SalesByItem is the per-item sales breakdown (FLAG-21). The repo returns items best-selling first;
// topN (when > 0) caps the returned list, and Top/Lowest convenience pointers come from the full
// result's head and tail so the UI's "best/lowest selling" tiles bind without re-sorting.
func (s *service) SalesByItem(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range, topN int) httpx.ServiceResult[ItemSalesView] {
	if !rng.valid() {
		return badRange[ItemSalesView]()
	}
	rows, err := s.repo.SalesByItem(ctx, businessID, branchID, rng)
	if err != nil {
		return persist[ItemSalesView]("sales by item", err)
	}
	// #19: per-item refunds, keyed by item id, folded onto each row (net = gross − refund).
	refundRows, err := s.repo.RefundsByItem(ctx, businessID, branchID, rng)
	if err != nil {
		return persist[ItemSalesView]("refunds by item", err)
	}
	refundByItem := make(map[string]db.ReportRefundsByItemRow, len(refundRows))
	for _, rr := range refundRows {
		refundByItem[rr.ItemID.String()] = rr
	}
	all := make([]ItemSales, 0, len(rows))
	for _, r := range rows {
		v := toItemSales(r, s.currency)
		if rr, ok := refundByItem[v.ItemID]; ok {
			v.Refund = money.New(rr.RefundedMinor, s.currency)
			v.RefundedQty = rr.RefundedQty
		}
		v.Net = money.New(v.Gross.Amount()-v.Refund.Amount(), s.currency)
		all = append(all, v)
	}
	view := ItemSalesView{Items: all, From: iso(rng.From), To: iso(rng.To)}
	if len(all) > 0 {
		top, lowest := all[0], all[len(all)-1]
		view.Top, view.Lowest = &top, &lowest
	}
	if topN > 0 && len(view.Items) > topN {
		view.Items = view.Items[:topN]
	}
	if view.Items == nil {
		view.Items = []ItemSales{}
	}
	return httpx.Ok(view, CodeSalesItems)
}

// WaiterCallsBreakdown is the by-waiter + by-reason report (FLAG-21), the per-entity detail the
// headline WaiterCalls view lacks.
func (s *service) WaiterCallsBreakdown(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[WaiterCallsBreakdown] {
	if !rng.valid() {
		return badRange[WaiterCallsBreakdown]()
	}
	wRows, err := s.repo.WaiterCallsByWaiter(ctx, businessID, branchID, rng)
	if err != nil {
		return persist[WaiterCallsBreakdown]("waiter calls by waiter", err)
	}
	rRows, err := s.repo.WaiterCallsByReason(ctx, businessID, branchID, rng)
	if err != nil {
		return persist[WaiterCallsBreakdown]("waiter calls by reason", err)
	}
	out := WaiterCallsBreakdown{
		ByWaiter: make([]WaiterCallStat, 0, len(wRows)),
		ByReason: make([]ReasonStat, 0, len(rRows)),
		From:     iso(rng.From), To: iso(rng.To),
	}
	for _, r := range wRows {
		out.ByWaiter = append(out.ByWaiter, toWaiterStat(r))
	}
	for _, r := range rRows {
		out.ByReason = append(out.ByReason, toReasonStat(r))
	}
	return httpx.Ok(out, CodeWaiterBreakdown)
}

// SummaryCompare returns the window's summary, the immediately preceding equal-length window's
// summary, and the period-over-period deltas (FLAG-21). The previous window is [from-len, from).
func (s *service) SummaryCompare(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[SummaryComparison] {
	if !rng.valid() {
		return badRange[SummaryComparison]()
	}
	prev := Range{From: rng.From.Add(-rng.To.Sub(rng.From)), To: rng.From}
	cur, err := s.repo.OrderSummary(ctx, businessID, branchID, rng)
	if err != nil {
		return persist[SummaryComparison]("order summary", err)
	}
	pre, err := s.repo.OrderSummary(ctx, businessID, branchID, prev)
	if err != nil {
		return persist[SummaryComparison]("order summary (previous)", err)
	}
	curRef, err := s.repo.RefundsTotal(ctx, businessID, branchID, rng) // #19
	if err != nil {
		return persist[SummaryComparison]("refunds total", err)
	}
	preRef, err := s.repo.RefundsTotal(ctx, businessID, branchID, prev)
	if err != nil {
		return persist[SummaryComparison]("refunds total (previous)", err)
	}
	return httpx.Ok(SummaryComparison{
		Current:  toSummary(cur, curRef, s.currency, rng),
		Previous: toSummary(pre, preRef, s.currency, prev),
		Deltas: SummaryDelta{
			Orders:    pctDelta(cur.Orders, pre.Orders),
			PaidGross: pctDelta(cur.PaidGrossMinor, pre.PaidGrossMinor),
			Gross:     pctDelta(cur.GrossMinor, pre.GrossMinor),
		},
	}, CodeSummaryCompare)
}

// ensure the concrete service satisfies the controller surface.
var _ controllerService = (*service)(nil)

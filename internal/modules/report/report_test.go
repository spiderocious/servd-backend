package report

import (
	"context"
	"errors"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

type fakeRepo struct {
	summary db.ReportOrderSummaryRow
	// prevSummary, when non-nil, is returned by OrderSummary for the EARLIER of two ranges seen — it
	// lets SummaryCompare tests give the current and previous windows distinct totals.
	prevSummary *db.ReportOrderSummaryRow
	firstFrom   *time.Time
	sales       []db.ReportSalesByDayRow
	pays        []db.ReportPaymentsByMethodRow
	calls       db.ReportWaiterCallsRow
	items       []db.ReportSalesByItemRow
	byWaiter    []db.ReportWaiterCallsByWaiterRow
	byReason    []db.ReportWaiterCallsByReasonRow
	err         error
	gotBranch   *uuid.UUID
}

func (f *fakeRepo) OrderSummary(_ context.Context, _ uuid.UUID, branchID *uuid.UUID, rng Range) (db.ReportOrderSummaryRow, error) {
	f.gotBranch = branchID
	// SummaryCompare asks for the current window, then the previous one (an earlier From). When a
	// prevSummary is set, hand it back for that earlier window so the two differ.
	if f.prevSummary != nil {
		if f.firstFrom == nil {
			from := rng.From
			f.firstFrom = &from
		} else if rng.From.Before(*f.firstFrom) {
			return *f.prevSummary, f.err
		}
	}
	return f.summary, f.err
}
func (f *fakeRepo) SalesByDay(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ Range) ([]db.ReportSalesByDayRow, error) {
	return f.sales, f.err
}
func (f *fakeRepo) PaymentsByMethod(_ context.Context, _ uuid.UUID, _ Range) ([]db.ReportPaymentsByMethodRow, error) {
	return f.pays, f.err
}
func (f *fakeRepo) WaiterCalls(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ Range) (db.ReportWaiterCallsRow, error) {
	return f.calls, f.err
}
func (f *fakeRepo) SalesByItem(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ Range) ([]db.ReportSalesByItemRow, error) {
	return f.items, f.err
}
func (f *fakeRepo) WaiterCallsByWaiter(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ Range) ([]db.ReportWaiterCallsByWaiterRow, error) {
	return f.byWaiter, f.err
}
func (f *fakeRepo) WaiterCallsByReason(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ Range) ([]db.ReportWaiterCallsByReasonRow, error) {
	return f.byReason, f.err
}

func okRange() Range {
	return Range{From: time.Now().Add(-24 * time.Hour), To: time.Now()}
}

func codeOf[T any](r httpx.ServiceResult[T]) string {
	if r.IsOk() {
		return r.SuccessCode().Identity
	}
	return r.Failure().Code.Identity
}

func TestSummary_BadRange(t *testing.T) {
	s := NewService(&fakeRepo{}, "NGN")
	inverted := Range{From: time.Now(), To: time.Now().Add(-time.Hour)}
	r := s.Summary(context.Background(), uuid.New(), nil, inverted)
	if r.IsOk() || codeOf(r) != CodeBadRange.Identity {
		t.Fatalf("want bad-range, got ok=%v code=%v", r.IsOk(), codeOf(r))
	}
}

func TestSummary_EmptyRange_Rejected(t *testing.T) {
	s := NewService(&fakeRepo{}, "NGN")
	now := time.Now()
	r := s.Summary(context.Background(), uuid.New(), nil, Range{From: now, To: now}) // from == to
	if r.IsOk() || codeOf(r) != CodeBadRange.Identity {
		t.Fatalf("an empty window (from==to) must be rejected, got ok=%v code=%v", r.IsOk(), codeOf(r))
	}
}

func TestSummary_OK_MapsMoneyAndCurrency(t *testing.T) {
	repo := &fakeRepo{summary: db.ReportOrderSummaryRow{
		Orders: 10, PaidOrders: 8, VoidedOrders: 1,
		GrossMinor: 150000, TaxMinor: 11250, ServiceMinor: 7500, DiscountMinor: 2000, PaidGrossMinor: 120000,
	}}
	s := NewService(repo, "NGN")
	r := s.Summary(context.Background(), uuid.New(), nil, okRange())
	if !r.IsOk() || codeOf(r) != CodeSummary.Identity {
		t.Fatalf("want summary OK, got ok=%v code=%v", r.IsOk(), codeOf(r))
	}
	v := r.Value()
	if v.Gross.Amount() != 150000 || v.Gross.Currency() != money.NGN {
		t.Fatalf("gross money mismatch: %+v", v.Gross)
	}
	if v.PaidOrders != 8 || v.VoidedOrders != 1 {
		t.Fatalf("counts mismatch: %+v", v)
	}
	if v.From == "" || v.To == "" {
		t.Fatalf("window must be echoed as ISO strings")
	}
}

func TestSummary_BranchThreadedThrough(t *testing.T) {
	repo := &fakeRepo{}
	s := NewService(repo, "NGN")
	branch := uuid.New()
	_ = s.Summary(context.Background(), uuid.New(), &branch, okRange())
	if repo.gotBranch == nil || *repo.gotBranch != branch {
		t.Fatalf("branch filter must reach the repo, got %v", repo.gotBranch)
	}
}

func TestSummary_PersistError(t *testing.T) {
	s := NewService(&fakeRepo{err: errors.New("boom")}, "NGN")
	r := s.Summary(context.Background(), uuid.New(), nil, okRange())
	if r.IsOk() || codeOf(r) != CodePersist.Identity {
		t.Fatalf("want persist error, got ok=%v code=%v", r.IsOk(), codeOf(r))
	}
}

func TestSales_OK(t *testing.T) {
	repo := &fakeRepo{sales: []db.ReportSalesByDayRow{
		{Day: time.Now(), Orders: 3, GrossMinor: 45000},
		{Day: time.Now().Add(-24 * time.Hour), Orders: 1, GrossMinor: 12000},
	}}
	s := NewService(repo, "NGN")
	r := s.Sales(context.Background(), uuid.New(), nil, okRange())
	if !r.IsOk() || len(r.Value()) != 2 {
		t.Fatalf("want 2 points, got ok=%v n=%d", r.IsOk(), len(r.Value()))
	}
	if r.Value()[0].Gross.Amount() != 45000 {
		t.Fatalf("gross mapping wrong")
	}
}

func TestPayments_OK_DefaultCurrency(t *testing.T) {
	repo := &fakeRepo{pays: []db.ReportPaymentsByMethodRow{
		{Method: "card", Payments: 5, AmountMinor: 90000, FeeMinor: 1350},
		{Method: "cash", Payments: 2, AmountMinor: 30000, FeeMinor: 0},
	}}
	s := NewService(repo, "") // empty -> NGN default
	r := s.Payments(context.Background(), uuid.New(), okRange())
	if !r.IsOk() || len(r.Value()) != 2 {
		t.Fatalf("want 2 slices")
	}
	if r.Value()[0].Amount.Currency() != money.NGN {
		t.Fatalf("empty currency must default to NGN")
	}
}

func TestWaiterCalls_PctComputed(t *testing.T) {
	repo := &fakeRepo{calls: db.ReportWaiterCallsRow{
		Calls: 10, Completed: 9, Cancelled: 1, AvgResponseSeconds: 73.5, WithinTwoMin: 7,
	}}
	s := NewService(repo, "NGN")
	r := s.WaiterCalls(context.Background(), uuid.New(), nil, okRange())
	if !r.IsOk() {
		t.Fatalf("want OK")
	}
	v := r.Value()
	if v.WithinTwoMinPct != 70 {
		t.Fatalf("within-2min pct should be 70, got %v", v.WithinTwoMinPct)
	}
	if v.AvgResponseSecs != 73.5 {
		t.Fatalf("avg response carried wrong: %v", v.AvgResponseSecs)
	}
}

func TestWaiterCalls_ZeroCalls_NoDivByZero(t *testing.T) {
	s := NewService(&fakeRepo{calls: db.ReportWaiterCallsRow{}}, "NGN")
	r := s.WaiterCalls(context.Background(), uuid.New(), nil, okRange())
	if !r.IsOk() || r.Value().WithinTwoMinPct != 0 {
		t.Fatalf("zero calls must yield 0%% with no panic, got ok=%v pct=%v", r.IsOk(), r.Value().WithinTwoMinPct)
	}
}

// ===================== FLAG-21: itemized / per-entity / comparison =====================

func TestSalesByItem_TopLowestAndCap(t *testing.T) {
	// repo returns best-selling first (that's the query's contract)
	repo := &fakeRepo{items: []db.ReportSalesByItemRow{
		{ItemID: uuid.New(), ItemName: "Jollof", Qty: 40, Orders: 30, GrossMinor: 400000},
		{ItemID: uuid.New(), ItemName: "Suya", Qty: 25, Orders: 20, GrossMinor: 250000},
		{ItemID: uuid.New(), ItemName: "Water", Qty: 5, Orders: 5, GrossMinor: 5000},
	}}
	s := NewService(repo, "NGN")
	r := s.SalesByItem(context.Background(), uuid.New(), nil, okRange(), 0)
	if !r.IsOk() || codeOf(r) != CodeSalesItems.Identity {
		t.Fatalf("want sales-items OK, got ok=%v code=%v", r.IsOk(), codeOf(r))
	}
	v := r.Value()
	if v.Top == nil || v.Top.Name != "Jollof" || v.Top.Gross.Amount() != 400000 {
		t.Fatalf("top should be best-selling Jollof, got %+v", v.Top)
	}
	if v.Lowest == nil || v.Lowest.Name != "Water" {
		t.Fatalf("lowest should be Water, got %+v", v.Lowest)
	}
	// ?top=2 caps the list but Top/Lowest still reflect the full set
	r2 := s.SalesByItem(context.Background(), uuid.New(), nil, okRange(), 2)
	if n := len(r2.Value().Items); n != 2 {
		t.Fatalf("top=2 should cap the list to 2, got %d", n)
	}
	if r2.Value().Lowest.Name != "Water" {
		t.Fatalf("lowest must come from the full set, not the capped list: %+v", r2.Value().Lowest)
	}
}

func TestSalesByItem_Empty_NonNilSlice(t *testing.T) {
	s := NewService(&fakeRepo{}, "NGN")
	r := s.SalesByItem(context.Background(), uuid.New(), nil, okRange(), 0)
	if !r.IsOk() {
		t.Fatalf("empty should still be OK")
	}
	if r.Value().Items == nil {
		t.Fatalf("items must serialize as [] not null")
	}
	if r.Value().Top != nil || r.Value().Lowest != nil {
		t.Fatalf("no sales → top/lowest nil")
	}
}

func TestWaiterCallsBreakdown_WaiterAndReason(t *testing.T) {
	wid := uuid.New()
	rid := uuid.New()
	repo := &fakeRepo{
		byWaiter: []db.ReportWaiterCallsByWaiterRow{
			{WaiterID: pgUUID(wid), WaiterName: "Ada", Calls: 12, Completed: 11, AvgResponseSeconds: 55.0},
		},
		byReason: []db.ReportWaiterCallsByReasonRow{
			{ReasonID: pgUUID(rid), ReasonLabel: "Need cutlery", Calls: 7, Completed: 7},
			{ReasonID: pgtype.UUID{}, ReasonLabel: "", Calls: 3, Completed: 2}, // NULL reason → "Unspecified"
		},
	}
	s := NewService(repo, "NGN")
	r := s.WaiterCallsBreakdown(context.Background(), uuid.New(), nil, okRange())
	if !r.IsOk() || codeOf(r) != CodeWaiterBreakdown.Identity {
		t.Fatalf("want breakdown OK, got ok=%v code=%v", r.IsOk(), codeOf(r))
	}
	v := r.Value()
	if len(v.ByWaiter) != 1 || v.ByWaiter[0].Name != "Ada" || v.ByWaiter[0].WaiterID != wid.String() {
		t.Fatalf("waiter row mismapped: %+v", v.ByWaiter)
	}
	if len(v.ByReason) != 2 {
		t.Fatalf("want 2 reason rows, got %d", len(v.ByReason))
	}
	if v.ByReason[1].ReasonID != "" || v.ByReason[1].Label != "Unspecified" {
		t.Fatalf("NULL reason must map to empty id + 'Unspecified': %+v", v.ByReason[1])
	}
}

func TestSummaryCompare_DeltasAndZeroBase(t *testing.T) {
	prev := db.ReportOrderSummaryRow{Orders: 50, GrossMinor: 100000, PaidGrossMinor: 80000}
	repo := &fakeRepo{
		summary:     db.ReportOrderSummaryRow{Orders: 75, GrossMinor: 150000, PaidGrossMinor: 120000},
		prevSummary: &prev,
	}
	s := NewService(repo, "NGN")
	r := s.SummaryCompare(context.Background(), uuid.New(), nil, okRange())
	if !r.IsOk() || codeOf(r) != CodeSummaryCompare.Identity {
		t.Fatalf("want compare OK, got ok=%v code=%v", r.IsOk(), codeOf(r))
	}
	v := r.Value()
	if v.Current.Orders != 75 || v.Previous.Orders != 50 {
		t.Fatalf("current/previous mixed up: cur=%d prev=%d", v.Current.Orders, v.Previous.Orders)
	}
	if v.Deltas.Orders == nil || *v.Deltas.Orders != 50 { // (75-50)/50 = +50%
		t.Fatalf("orders delta should be +50%%, got %v", v.Deltas.Orders)
	}
	if v.Deltas.PaidGross == nil || *v.Deltas.PaidGross != 50 { // (120000-80000)/80000 = +50%
		t.Fatalf("paidGross delta should be +50%%, got %v", v.Deltas.PaidGross)
	}

	// zero previous base → nil delta (UI shows "—"), no divide-by-zero
	repo2 := &fakeRepo{
		summary:     db.ReportOrderSummaryRow{Orders: 10, GrossMinor: 20000, PaidGrossMinor: 15000},
		prevSummary: &db.ReportOrderSummaryRow{}, // all zero
	}
	r2 := NewService(repo2, "NGN").SummaryCompare(context.Background(), uuid.New(), nil, okRange())
	if r2.Value().Deltas.Orders != nil || r2.Value().Deltas.PaidGross != nil {
		t.Fatalf("zero base must yield nil deltas, got %+v", r2.Value().Deltas)
	}
}

func pgUUID(id uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: id, Valid: true} }

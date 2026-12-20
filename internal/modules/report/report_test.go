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
	payItems    []db.ReportPaymentItemsRow
	gotStatus   *string
	gotLimit    int32
	calls       db.ReportWaiterCallsRow
	prep        db.ReportPrepTimeRow
	items       []db.ReportSalesByItemRow
	byWaiter    []db.ReportWaiterCallsByWaiterRow
	byReason    []db.ReportWaiterCallsByReasonRow
	refundTotal int64                          // #19
	refundItems []db.ReportRefundsByItemRow    // #19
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
func (f *fakeRepo) PaymentItems(_ context.Context, _ uuid.UUID, _ Range, status *string, limit int32) ([]db.ReportPaymentItemsRow, error) {
	f.gotStatus, f.gotLimit = status, limit
	return f.payItems, f.err
}
func (f *fakeRepo) WaiterCalls(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ Range) (db.ReportWaiterCallsRow, error) {
	return f.calls, f.err
}
func (f *fakeRepo) PrepTime(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ Range) (db.ReportPrepTimeRow, error) {
	return f.prep, f.err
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
func (f *fakeRepo) RefundsTotal(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ Range) (int64, error) {
	return f.refundTotal, f.err
}
func (f *fakeRepo) RefundsByItem(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ Range) ([]db.ReportRefundsByItemRow, error) {
	return f.refundItems, f.err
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

// #17: each item-sales row carries the item's current category (id + name); a deleted item (no
// current category row) reads null for both.
func TestSalesByItem_CarriesCategory(t *testing.T) {
	catID := uuid.New()
	repo := &fakeRepo{items: []db.ReportSalesByItemRow{
		{ItemID: uuid.New(), ItemName: "Jollof", CategoryID: pgUUID(catID), CategoryName: strptr("Mains"), Qty: 40, Orders: 30, GrossMinor: 400000},
		{ItemID: uuid.New(), ItemName: "Deleted dish", Qty: 5, Orders: 5, GrossMinor: 5000}, // category null
	}}
	s := NewService(repo, "NGN")
	r := s.SalesByItem(context.Background(), uuid.New(), nil, okRange(), 0)
	if !r.IsOk() {
		t.Fatalf("want OK, got %v", codeOf(r))
	}
	items := r.Value().Items
	if items[0].CategoryID == nil || *items[0].CategoryID != catID.String() {
		t.Fatalf("Jollof categoryId should map through, got %+v", items[0].CategoryID)
	}
	if items[0].CategoryName == nil || *items[0].CategoryName != "Mains" {
		t.Fatalf("Jollof categoryName should be Mains, got %+v", items[0].CategoryName)
	}
	if items[1].CategoryID != nil || items[1].CategoryName != nil {
		t.Fatalf("deleted item should have null category, got id=%+v name=%+v", items[1].CategoryID, items[1].CategoryName)
	}
}

// #19: the sales report folds per-item refunds onto each row (net = gross − refund) and the summary
// carries a top-level Refunds + Net (paidGross − refunds).
func TestSalesByItem_FoldsRefunds(t *testing.T) {
	jollof := uuid.New()
	repo := &fakeRepo{
		items: []db.ReportSalesByItemRow{
			{ItemID: jollof, ItemName: "Jollof", Qty: 10, Orders: 8, GrossMinor: 1000000},
			{ItemID: uuid.New(), ItemName: "Water", Qty: 5, Orders: 5, GrossMinor: 50000}, // no refunds
		},
		refundItems: []db.ReportRefundsByItemRow{
			{ItemID: jollof, RefundedMinor: 300000, RefundedQty: 3},
		},
	}
	v := NewService(repo, "NGN").SalesByItem(context.Background(), uuid.New(), nil, okRange(), 0).Value()
	if v.Items[0].Refund.Amount() != 300000 || v.Items[0].RefundedQty != 3 {
		t.Fatalf("Jollof refund mismapped: %+v", v.Items[0])
	}
	if v.Items[0].Net.Amount() != 700000 { // 1000000 − 300000
		t.Fatalf("Jollof net should be 700000, got %d", v.Items[0].Net.Amount())
	}
	if v.Items[1].Refund.Amount() != 0 || v.Items[1].Net.Amount() != 50000 {
		t.Fatalf("Water (no refund) net should equal gross: %+v", v.Items[1])
	}
}

func TestSummary_CarriesRefundsAndNet(t *testing.T) {
	repo := &fakeRepo{
		summary:     db.ReportOrderSummaryRow{Orders: 10, PaidGrossMinor: 1000000, GrossMinor: 1000000},
		refundTotal: 250000,
	}
	v := NewService(repo, "NGN").Summary(context.Background(), uuid.New(), nil, okRange()).Value()
	if v.Refunds.Amount() != 250000 {
		t.Fatalf("summary refunds should be 250000, got %d", v.Refunds.Amount())
	}
	if v.Net.Amount() != 750000 { // paidGross 1000000 − refunds 250000
		t.Fatalf("summary net should be 750000, got %d", v.Net.Amount())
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
			{WaiterID: pgUUID(wid), WaiterName: "Ada", Calls: 12, Completed: 11, AvgResponseSeconds: 55.0,
				FastestResponseSeconds: 12.0, TopAreaName: "Terrace", TopTableLabel: "T4"}, // #21
			{WaiterID: pgUUID(uuid.New()), WaiterName: "Bimpe", Calls: 3, Completed: 3, AvgResponseSeconds: 40.0,
				FastestResponseSeconds: 20.0, TopAreaName: "", TopTableLabel: ""}, // #21 no area/table → null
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
	if len(v.ByWaiter) != 2 || v.ByWaiter[0].Name != "Ada" || v.ByWaiter[0].WaiterID != wid.String() {
		t.Fatalf("waiter row mismapped: %+v", v.ByWaiter)
	}
	// #21: fastest + top area + top table map through; blank area/table → null.
	ada := v.ByWaiter[0]
	if ada.FastestResponseSecs != 12.0 {
		t.Fatalf("fastest should be 12, got %v", ada.FastestResponseSecs)
	}
	if ada.TopAreaName == nil || *ada.TopAreaName != "Terrace" || ada.TopTable == nil || *ada.TopTable != "T4" {
		t.Fatalf("Ada top area/table mismapped: area=%v table=%v", ada.TopAreaName, ada.TopTable)
	}
	if bimpe := v.ByWaiter[1]; bimpe.TopAreaName != nil || bimpe.TopTable != nil {
		t.Fatalf("blank area/table should be null, got area=%v table=%v", bimpe.TopAreaName, bimpe.TopTable)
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
func strptr(s string) *string         { return &s }

// --- #18 itemized payments ---

func TestPaymentItems_BadRange(t *testing.T) {
	s := NewService(&fakeRepo{}, "NGN")
	inverted := Range{From: time.Now(), To: time.Now().Add(-time.Hour)}
	r := s.PaymentItems(context.Background(), uuid.New(), inverted, "", 0)
	if r.IsOk() || codeOf(r) != CodeBadRange.Identity {
		t.Fatalf("want bad-range, got ok=%v code=%v", r.IsOk(), codeOf(r))
	}
}

func TestPaymentItems_UnknownStatusRejected(t *testing.T) {
	s := NewService(&fakeRepo{}, "NGN")
	r := s.PaymentItems(context.Background(), uuid.New(), okRange(), "bogus", 0)
	if r.IsOk() || codeOf(r) != CodeBadRange.Identity {
		t.Fatalf("unknown status must be rejected, got ok=%v code=%v", r.IsOk(), codeOf(r))
	}
}

func TestPaymentItems_DefaultsAndClampLimit(t *testing.T) {
	repo := &fakeRepo{}
	s := NewService(repo, "NGN")

	// no limit → default 100, no status filter
	s.PaymentItems(context.Background(), uuid.New(), okRange(), "", 0)
	if repo.gotLimit != paymentItemsDefaultLimit {
		t.Fatalf("want default limit %d, got %d", paymentItemsDefaultLimit, repo.gotLimit)
	}
	if repo.gotStatus != nil {
		t.Fatalf("empty status must pass nil, got %v", *repo.gotStatus)
	}

	// over-max → clamped
	s.PaymentItems(context.Background(), uuid.New(), okRange(), "successful", 99999)
	if repo.gotLimit != paymentItemsMaxLimit {
		t.Fatalf("want clamped limit %d, got %d", paymentItemsMaxLimit, repo.gotLimit)
	}
	if repo.gotStatus == nil || *repo.gotStatus != "successful" {
		t.Fatalf("status filter must pass through, got %v", repo.gotStatus)
	}
}

func TestPaymentItems_MapsRowsAndDerivesLabel(t *testing.T) {
	orderID := uuid.New()
	oref := "SV-ORD-ABC123"
	bank := "BANK_TRANSFER"
	paid := time.Now()
	repo := &fakeRepo{payItems: []db.ReportPaymentItemsRow{
		{
			ID: uuid.New(), Ref: "SV-PAY-1", OrderID: pgUUID(orderID), OrderRef: &oref,
			Method: "transfer", Channel: &bank, Provider: "paystack",
			AmountMinor: 500000, FeeMinor: 15000, Currency: "NGN", Status: "successful",
			CreatedAt: time.Now(), PaidAt: &paid,
		},
		{
			ID: uuid.New(), Ref: "SV-PAY-2", Method: "cash", Provider: "mock",
			AmountMinor: 200000, Currency: "NGN", Status: "successful", CreatedAt: time.Now(),
		},
	}}
	r := NewService(repo, "NGN").PaymentItems(context.Background(), uuid.New(), okRange(), "", 50)
	if !r.IsOk() || codeOf(r) != CodePaymentItems.Identity {
		t.Fatalf("want ok payment-items, got ok=%v code=%v", r.IsOk(), codeOf(r))
	}
	rows := r.Value()
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d", len(rows))
	}
	// transfer + BANK_TRANSFER channel → "Bank transfer · BANK_TRANSFER"; order linked
	if rows[0].MethodLabel != "Bank transfer · BANK_TRANSFER" {
		t.Fatalf("derived label wrong: %q", rows[0].MethodLabel)
	}
	if rows[0].OrderID == nil || *rows[0].OrderID != orderID.String() || rows[0].OrderRef == nil || *rows[0].OrderRef != oref {
		t.Fatalf("order linkage wrong: %+v", rows[0])
	}
	if rows[0].Amount.Amount() != 500000 || rows[0].Fee.Amount() != 15000 {
		t.Fatalf("money mapping wrong: %d", rows[0].Amount.Amount())
	}
	if rows[0].PaidAt == nil {
		t.Fatal("paidAt should map when set")
	}
	// cash, no channel, no order → plain "Cash", null order fields
	if rows[1].MethodLabel != "Cash" || rows[1].OrderID != nil || rows[1].OrderRef != nil || rows[1].PaidAt != nil {
		t.Fatalf("cash row mapping wrong: %+v", rows[1])
	}
}

// #18: when the provider reported masked method detail, methodLabel weaves it in (card brand+last-4,
// sending bank, USSD code); with none, it falls back to method + channel without fabricating.
func TestPaymentItems_RichMethodLabel(t *testing.T) {
	brand, last4, bank, ussd := "visa", "4417", "GTBank", "*737#"
	cardCh, bankCh, ussdCh := "CARD", "BANK_TRANSFER", "USSD"
	repo := &fakeRepo{payItems: []db.ReportPaymentItemsRow{
		{ID: uuid.New(), Ref: "SV-PAY-C", Method: "card", Channel: &cardCh, Provider: "paystack",
			CardBrand: &brand, CardLast4: &last4, AmountMinor: 500000, Currency: "NGN", Status: "successful", CreatedAt: time.Now()},
		{ID: uuid.New(), Ref: "SV-PAY-B", Method: "transfer", Channel: &bankCh, Provider: "paystack",
			BankName: &bank, AmountMinor: 500000, Currency: "NGN", Status: "successful", CreatedAt: time.Now()},
		{ID: uuid.New(), Ref: "SV-PAY-U", Method: "ussd", Channel: &ussdCh, Provider: "paystack",
			UssdCode: &ussd, AmountMinor: 500000, Currency: "NGN", Status: "successful", CreatedAt: time.Now()},
		{ID: uuid.New(), Ref: "SV-PAY-CPLAIN", Method: "card", Channel: &cardCh, Provider: "paystack",
			AmountMinor: 500000, Currency: "NGN", Status: "successful", CreatedAt: time.Now()}, // no last-4 → no fabrication
	}}
	rows := NewService(repo, "NGN").PaymentItems(context.Background(), uuid.New(), okRange(), "", 50).Value()
	// last row: card with a "CARD" channel (== method, case-insensitive) and no last-4 → plain "Card".
	want := []string{"Visa •• 4417", "Bank transfer · GTBank", "USSD · *737#", "Card"}
	for i, w := range want {
		if rows[i].MethodLabel != w {
			t.Fatalf("row %d label = %q, want %q", i, rows[i].MethodLabel, w)
		}
	}
}

// #20: the CSV export builders render the same report data as rows — money as major-unit decimals
// with a currency column, nullable category/order as an empty cell — in a stable column order.
func TestSalesItemsCSV_Rows(t *testing.T) {
	cat := "Mains"
	v := ItemSalesView{Items: []ItemSales{
		{Name: "Jollof", CategoryName: &cat, Qty: 3, Orders: 2, Gross: money.New(450000, money.NGN)},
		{Name: "Retired", CategoryName: nil, Qty: 1, Orders: 1, Gross: money.New(150000, money.NGN)},
	}}
	header, rows := salesItemsCSV(v)
	if len(header) != 8 || header[0] != "Item" || header[4] != "Gross" || header[5] != "Refund" || header[7] != "Currency" {
		t.Fatalf("header wrong: %v", header)
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d", len(rows))
	}
	// NGN has 2 decimals → 450000 minor = 4500 major. Currency is now the last column (index 7).
	if rows[0][1] != "Mains" || rows[0][4] != "4500" || rows[0][7] != "NGN" {
		t.Fatalf("jollof row wrong: %v", rows[0])
	}
	if rows[1][1] != "" { // null category → empty cell
		t.Fatalf("null category should be empty, got %q", rows[1][1])
	}
}

func TestPaymentItemsCSV_Rows(t *testing.T) {
	ordRef := "SV-ORD-1"
	items := []PaymentItemView{
		{Ref: "SV-PAY-1", OrderRef: &ordRef, MethodLabel: "Card", Provider: "mock",
			Amount: money.New(500000, money.NGN), Fee: money.New(7500, money.NGN), Status: "successful", CreatedAt: "2026-12-19T10:00:00Z"},
		{Ref: "SV-PAY-2", OrderRef: nil, MethodLabel: "Bank transfer", Provider: "mock",
			Amount: money.New(250000, money.NGN), Fee: money.New(0, money.NGN), Status: "refunded", CreatedAt: "2026-12-19T11:00:00Z"},
	}
	header, rows := paymentItemsCSV(items)
	if len(header) != 9 || header[0] != "Time" || header[8] != "Status" {
		t.Fatalf("header wrong: %v", header)
	}
	if rows[0][1] != "SV-PAY-1" || rows[0][2] != "SV-ORD-1" || rows[0][5] != "5000" || rows[0][7] != "NGN" {
		t.Fatalf("payment row 0 wrong: %v", rows[0])
	}
	if rows[1][2] != "" { // null order → empty cell
		t.Fatalf("null order should be empty, got %q", rows[1][2])
	}
}

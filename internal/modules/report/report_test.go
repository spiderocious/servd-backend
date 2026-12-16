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
)

type fakeRepo struct {
	summary db.ReportOrderSummaryRow
	sales   []db.ReportSalesByDayRow
	pays    []db.ReportPaymentsByMethodRow
	calls   db.ReportWaiterCallsRow
	err     error
	gotBranch *uuid.UUID
}

func (f *fakeRepo) OrderSummary(_ context.Context, _ uuid.UUID, branchID *uuid.UUID, _ Range) (db.ReportOrderSummaryRow, error) {
	f.gotBranch = branchID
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

package report

import (
	"context"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

type service struct {
	repo     Repository
	currency money.Currency
}

func NewService(repo Repository, currency string) *service {
	cur := money.Currency(currency)
	if currency == "" {
		cur = money.NGN
	}
	return &service{repo: repo, currency: cur}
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
	return httpx.Ok(toSummary(row, s.currency, rng), CodeSummary)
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

// ensure the concrete service satisfies the controller surface.
var _ controllerService = (*service)(nil)

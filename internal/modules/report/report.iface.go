package report

import (
	"context"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// Repository is the read-only aggregation seam over orders/payments/calls. All queries are
// business-scoped with an optional branch and a [from,to) time window.
type Repository interface {
	OrderSummary(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) (db.ReportOrderSummaryRow, error)
	SalesByDay(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) ([]db.ReportSalesByDayRow, error)
	PaymentsByMethod(ctx context.Context, businessID uuid.UUID, rng Range) ([]db.ReportPaymentsByMethodRow, error)
	PaymentItems(ctx context.Context, businessID uuid.UUID, rng Range, status *string, limit int32) ([]db.ReportPaymentItemsRow, error)
	WaiterCalls(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) (db.ReportWaiterCallsRow, error)
	PrepTime(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) (db.ReportPrepTimeRow, error)
	SalesByItem(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) ([]db.ReportSalesByItemRow, error)
	WaiterCallsByWaiter(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) ([]db.ReportWaiterCallsByWaiterRow, error)
	WaiterCallsByReason(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) ([]db.ReportWaiterCallsByReasonRow, error)
	RefundsTotal(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) (int64, error)                      // #19
	RefundsByItem(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) ([]db.ReportRefundsByItemRow, error) // #19
}

// controllerService is the owner-facing surface.
type controllerService interface {
	Summary(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[SummaryView]
	Sales(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[[]SalesPoint]
	Payments(ctx context.Context, businessID uuid.UUID, rng Range) httpx.ServiceResult[[]PaymentSlice]
	PaymentItems(ctx context.Context, businessID uuid.UUID, rng Range, status string, limit int) httpx.ServiceResult[[]PaymentItemView]
	WaiterCalls(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[WaiterCallsView]
	PrepTime(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[PrepTimeView]
	SalesByItem(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range, topN int) httpx.ServiceResult[ItemSalesView]
	WaiterCallsBreakdown(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[WaiterCallsBreakdown]
	SummaryCompare(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) httpx.ServiceResult[SummaryComparison]
	// PDF export (sprint-013, note-01 #11).
	RequestExport(ctx context.Context, businessID, requestedBy uuid.UUID, kind, rangeCode string) httpx.ServiceResult[ExportJobView]
	GetExport(ctx context.Context, businessID uuid.UUID, id string) httpx.ServiceResult[ExportJobView]
	ListExports(ctx context.Context, businessID uuid.UUID, limit int) httpx.ServiceResult[[]ExportJobView]
}

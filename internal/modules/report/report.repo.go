package report

import (
	"context"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepo struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{pool: pool, q: db.New(pool)} }

func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

func (r *pgRepo) OrderSummary(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) (db.ReportOrderSummaryRow, error) {
	return r.q.ReportOrderSummary(ctx, db.ReportOrderSummaryParams{
		BusinessID: businessID, BranchID: optUUID(branchID), FromTs: rng.From, ToTs: rng.To})
}
func (r *pgRepo) SalesByDay(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) ([]db.ReportSalesByDayRow, error) {
	return r.q.ReportSalesByDay(ctx, db.ReportSalesByDayParams{
		BusinessID: businessID, BranchID: optUUID(branchID), FromTs: rng.From, ToTs: rng.To})
}
func (r *pgRepo) PaymentsByMethod(ctx context.Context, businessID uuid.UUID, rng Range) ([]db.ReportPaymentsByMethodRow, error) {
	return r.q.ReportPaymentsByMethod(ctx, db.ReportPaymentsByMethodParams{
		BusinessID: businessID, FromTs: rng.From, ToTs: rng.To})
}
func (r *pgRepo) WaiterCalls(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) (db.ReportWaiterCallsRow, error) {
	return r.q.ReportWaiterCalls(ctx, db.ReportWaiterCallsParams{
		BusinessID: businessID, BranchID: optUUID(branchID), FromTs: rng.From, ToTs: rng.To})
}
func (r *pgRepo) SalesByItem(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) ([]db.ReportSalesByItemRow, error) {
	return r.q.ReportSalesByItem(ctx, db.ReportSalesByItemParams{
		BusinessID: businessID, BranchID: optUUID(branchID), FromTs: rng.From, ToTs: rng.To})
}
func (r *pgRepo) WaiterCallsByWaiter(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) ([]db.ReportWaiterCallsByWaiterRow, error) {
	return r.q.ReportWaiterCallsByWaiter(ctx, db.ReportWaiterCallsByWaiterParams{
		BusinessID: businessID, BranchID: optUUID(branchID), FromTs: rng.From, ToTs: rng.To})
}
func (r *pgRepo) WaiterCallsByReason(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, rng Range) ([]db.ReportWaiterCallsByReasonRow, error) {
	return r.q.ReportWaiterCallsByReason(ctx, db.ReportWaiterCallsByReasonParams{
		BusinessID: businessID, BranchID: optUUID(branchID), FromTs: rng.From, ToTs: rng.To})
}

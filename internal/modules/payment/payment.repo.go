package payment

import (
	"context"
	"errors"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/outbox"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepo struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{pool: pool, q: db.New(pool)} }

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// Tx runs fn inside one transaction with a tx-bound TxRepository.
func (r *pgRepo) Tx(ctx context.Context, fn func(TxRepository) error) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := fn(&txRepo{tx: tx, q: r.q.WithTx(tx)}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *pgRepo) CreatePayment(ctx context.Context, p db.CreatePaymentParams) (db.Payment, error) {
	return r.q.CreatePayment(ctx, p)
}
func (r *pgRepo) GetPayment(ctx context.Context, businessID, id uuid.UUID) (db.Payment, bool, error) {
	p, err := r.q.GetPayment(ctx, db.GetPaymentParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Payment{}, false, nil
	}
	return p, err == nil, err
}
func (r *pgRepo) GetPaymentByRef(ctx context.Context, ref string) (db.Payment, bool, error) {
	p, err := r.q.GetPaymentByRef(ctx, ref)
	if noRows(err) {
		return db.Payment{}, false, nil
	}
	return p, err == nil, err
}
func (r *pgRepo) GetPaymentByProviderRef(ctx context.Context, provider, providerRef string) (db.Payment, bool, error) {
	p, err := r.q.GetPaymentByProviderRef(ctx, db.GetPaymentByProviderRefParams{Provider: provider, ProviderRef: &providerRef})
	if noRows(err) {
		return db.Payment{}, false, nil
	}
	return p, err == nil, err
}
func (r *pgRepo) SetProviderRef(ctx context.Context, id uuid.UUID, providerRef string, hostedURL *string) error {
	return r.q.SetPaymentProviderRef(ctx, db.SetPaymentProviderRefParams{ProviderRef: &providerRef, HostedUrl: hostedURL, ID: id})
}
func (r *pgRepo) SetChargeRef(ctx context.Context, id uuid.UUID, chargeRef string) error {
	return r.q.SetPaymentChargeRef(ctx, db.SetPaymentChargeRefParams{ChargeRef: &chargeRef, ID: id})
}
func (r *pgRepo) ListForOrder(ctx context.Context, businessID, orderID uuid.UUID) ([]db.Payment, error) {
	return r.q.ListPaymentsForOrder(ctx, db.ListPaymentsForOrderParams{BusinessID: businessID, OrderID: pgtype.UUID{Bytes: orderID, Valid: true}})
}
func (r *pgRepo) ListForBusiness(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.Payment, error) {
	return r.q.ListPaymentsForBranchBusiness(ctx, db.ListPaymentsForBranchBusinessParams{BusinessID: businessID, Lim: limit})
}
func (r *pgRepo) GetByID(ctx context.Context, id uuid.UUID) (db.Payment, bool, error) {
	p, err := r.q.GetPaymentByID(ctx, id)
	if noRows(err) {
		return db.Payment{}, false, nil
	}
	return p, err == nil, err
}
func (r *pgRepo) ListPendingToReconcile(ctx context.Context, olderThan time.Time, limit int32) ([]db.Payment, error) {
	return r.q.ListPendingPaymentsToReconcile(ctx, db.ListPendingPaymentsToReconcileParams{OlderThan: olderThan, Lim: limit})
}

// --- tx-bound ---

type txRepo struct {
	tx pgx.Tx
	q  *db.Queries
}

func (r *txRepo) Tx() pgx.Tx { return r.tx }

func (r *txRepo) LockOrderForSettle(ctx context.Context, businessID, orderID uuid.UUID) (string, bool, error) {
	o, err := r.q.GetOrderForUpdate(ctx, db.GetOrderForUpdateParams{ID: orderID, BusinessID: businessID})
	if noRows(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if o.Status == "voided" {
		return "voided", true, nil // a cancelled order takes no money; RecordCash refuses on this
	}
	return o.PaymentState, true, nil
}

func (r *txRepo) LockPaymentForUpdate(ctx context.Context, businessID, paymentID uuid.UUID) (db.Payment, bool, error) {
	p, err := r.q.GetPaymentForUpdate(ctx, db.GetPaymentForUpdateParams{ID: paymentID, BusinessID: businessID})
	if noRows(err) {
		return db.Payment{}, false, nil
	}
	return p, err == nil, err
}

func (r *txRepo) SumRefundedMinor(ctx context.Context, paymentID uuid.UUID) (int64, error) {
	// Sprint 015: cumulative already-refunded minor now reads the wallet ledger (debit lines on the
	// business pending/available across the payment's refund journals), replacing the old ledger query.
	return r.q.SumRefundedMinorForWalletPayment(ctx, pgtype.UUID{Bytes: paymentID, Valid: true})
}

func (r *txRepo) CreatePayment(ctx context.Context, p db.CreatePaymentParams) (db.Payment, error) {
	return r.q.CreatePayment(ctx, p)
}

func (r *txRepo) MarkSuccessful(ctx context.Context, id uuid.UUID, providerRef *string, feeMinor int64, auth *providers.PaymentAuthDetail) (db.Payment, bool, error) {
	params := db.MarkPaymentSuccessfulParams{ProviderRef: providerRef, FeeMinor: feeMinor, ID: id}
	if auth != nil { // #18: persist whatever masked method detail the provider reported (blank ⇒ left null)
		params.CardBrand = blankToNilP(auth.CardBrand)
		params.CardLast4 = blankToNilP(auth.CardLast4)
		params.BankName = blankToNilP(auth.BankName)
		params.UssdCode = blankToNilP(auth.UssdCode)
	}
	p, err := r.q.MarkPaymentSuccessful(ctx, params)
	if noRows(err) {
		return db.Payment{}, false, nil // already not pending (idempotent replay)
	}
	return p, err == nil, err
}

func (r *txRepo) SetChargeRef(ctx context.Context, id uuid.UUID, chargeRef string) error {
	return r.q.SetPaymentChargeRef(ctx, db.SetPaymentChargeRefParams{ChargeRef: &chargeRef, ID: id})
}

// blankToNilP maps an empty string to a nil *string so a COALESCE in SQL keeps any existing value.
func blankToNilP(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (r *txRepo) MarkFailed(ctx context.Context, id uuid.UUID) (db.Payment, bool, error) {
	p, err := r.q.MarkPaymentFailed(ctx, id)
	if noRows(err) {
		return db.Payment{}, false, nil
	}
	return p, err == nil, err
}

func (r *txRepo) SetRefundStatus(ctx context.Context, businessID, id uuid.UUID, status string) error {
	return r.q.SetPaymentRefundStatus(ctx, db.SetPaymentRefundStatusParams{Status: status, ID: id, BusinessID: businessID})
}

func (r *txRepo) SetOrderPaymentState(ctx context.Context, businessID, orderID uuid.UUID, state string) error {
	return r.q.SetOrderPaymentState(ctx, db.SetOrderPaymentStateParams{PaymentState: state, ID: orderID, BusinessID: businessID})
}

// ListOrderLinesForPayment returns the order lines behind a payment for refund apportionment (#19).
func (r *txRepo) ListOrderLinesForPayment(ctx context.Context, paymentID uuid.UUID) ([]RefundableLine, error) {
	rows, err := r.q.ListOrderLinesForPayment(ctx, paymentID)
	if err != nil {
		return nil, err
	}
	out := make([]RefundableLine, 0, len(rows))
	for _, row := range rows {
		out = append(out, RefundableLine{
			OrderLineID: row.ID, ItemID: row.ItemID, ItemName: row.ItemNameSnapshot,
			Qty: row.Qty, LineTotalMinor: row.LineTotalMinor,
		})
	}
	return out, nil
}

// InsertRefundLine persists one apportioned refund line (#19).
func (r *txRepo) InsertRefundLine(ctx context.Context, in RefundLineWrite) error {
	var orderID pgtype.UUID
	if in.OrderID != nil {
		orderID = pgtype.UUID{Bytes: *in.OrderID, Valid: true}
	}
	return r.q.InsertRefundLine(ctx, db.InsertRefundLineParams{
		RefundID: in.RefundID, PaymentID: in.PaymentID, OrderID: orderID, OrderLineID: in.OrderLineID,
		ItemID: in.ItemID, ItemNameSnapshot: in.ItemName, Qty: in.Qty, AmountMinor: in.AmountMinor,
	})
}

func (r *txRepo) DeleteRefundLines(ctx context.Context, refundID uuid.UUID) error {
	return r.q.DeleteRefundLines(ctx, refundID)
}

func (r *txRepo) Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error {
	return outbox.Enqueue(ctx, r.tx, kind, businessID, branchID, payload)
}

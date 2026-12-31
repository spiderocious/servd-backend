package subscription

import (
	"context"
	"errors"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/outbox"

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

// optStr maps "" → nil for a nullable text column (sprint 016: card_customer_ref is NULL for one-slot
// providers).
func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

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

// --- plans ---

func (r *pgRepo) ListActivePlans(ctx context.Context) ([]db.Plan, error) {
	return r.q.ListActivePlans(ctx)
}
func (r *pgRepo) GetPlan(ctx context.Context, id uuid.UUID) (db.Plan, bool, error) {
	p, err := r.q.GetPlan(ctx, id)
	if noRows(err) {
		return db.Plan{}, false, nil
	}
	return p, err == nil, err
}
func (r *pgRepo) GetPlanByCode(ctx context.Context, code string) (db.Plan, bool, error) {
	p, err := r.q.GetPlanByCode(ctx, code)
	if noRows(err) {
		return db.Plan{}, false, nil
	}
	return p, err == nil, err
}

// --- subscriptions ---

func (r *pgRepo) GetForBusiness(ctx context.Context, businessID uuid.UUID) (db.Subscription, bool, error) {
	s, err := r.q.GetSubscriptionForBusiness(ctx, businessID)
	if noRows(err) {
		return db.Subscription{}, false, nil
	}
	return s, err == nil, err
}
func (r *pgRepo) GetForBusinessPurpose(ctx context.Context, businessID uuid.UUID, purpose string) (db.Subscription, bool, error) {
	s, err := r.q.GetSubscriptionForBusinessPurpose(ctx, db.GetSubscriptionForBusinessPurposeParams{BusinessID: businessID, Purpose: purpose})
	if noRows(err) {
		return db.Subscription{}, false, nil
	}
	return s, err == nil, err
}
func (r *pgRepo) GetSubscription(ctx context.Context, id uuid.UUID) (db.Subscription, bool, error) {
	s, err := r.q.GetSubscription(ctx, id)
	if noRows(err) {
		return db.Subscription{}, false, nil
	}
	return s, err == nil, err
}
func (r *pgRepo) GetByCustomerRef(ctx context.Context, customerRef string) (db.Subscription, bool, error) {
	s, err := r.q.GetSubscriptionByCustomerRef(ctx, optStr(customerRef))
	if noRows(err) {
		return db.Subscription{}, false, nil
	}
	return s, err == nil, err
}
func (r *pgRepo) CreateSubscription(ctx context.Context, p db.CreateSubscriptionParams) (db.Subscription, error) {
	return r.q.CreateSubscription(ctx, p)
}
func (r *pgRepo) SetPlan(ctx context.Context, businessID, id, planID uuid.UUID, cycle string) (db.Subscription, error) {
	return r.q.SetSubscriptionPlan(ctx, db.SetSubscriptionPlanParams{PlanID: planID, Cycle: cycle, ID: id, BusinessID: businessID})
}
func (r *pgRepo) SetCardAuth(ctx context.Context, businessID, id uuid.UUID, authRef, customerRef, provider string) (db.Subscription, error) {
	return r.q.SetSubscriptionCardAuth(ctx, db.SetSubscriptionCardAuthParams{
		CardAuthRef: &authRef, CardCustomerRef: optStr(customerRef), Provider: provider, ID: id, BusinessID: businessID,
	})
}
func (r *pgRepo) Activate(ctx context.Context, id uuid.UUID, authRef, customerRef string, remainderMinor int64, periodEnd time.Time) (db.Subscription, bool, error) {
	s, err := r.q.ActivateSubscription(ctx, db.ActivateSubscriptionParams{
		CardAuthRef: &authRef, CardCustomerRef: optStr(customerRef), RemainderMinor: remainderMinor,
		CurrentPeriodEnd: &periodEnd, ID: id,
	})
	if noRows(err) {
		return db.Subscription{}, false, nil // not pending_setup — already activated/cancelled
	}
	return s, err == nil, err
}
func (r *pgRepo) SetRemainder(ctx context.Context, id uuid.UUID, remainderMinor int64) (db.Subscription, error) {
	return r.q.SetSubscriptionRemainder(ctx, db.SetSubscriptionRemainderParams{RemainderMinor: remainderMinor, ID: id})
}
func (r *pgRepo) SetPendingCharge(ctx context.Context, id uuid.UUID, chargeRef string) error {
	return r.q.SetSubscriptionPendingCharge(ctx, db.SetSubscriptionPendingChargeParams{PendingChargeRef: optStr(chargeRef), ID: id})
}
func (r *pgRepo) Pause(ctx context.Context, businessID, id uuid.UUID, until *time.Time) (db.Subscription, bool, error) {
	s, err := r.q.PauseSubscription(ctx, db.PauseSubscriptionParams{PausedUntil: until, ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Subscription{}, false, nil // not active — no row updated
	}
	return s, err == nil, err
}
func (r *pgRepo) Resume(ctx context.Context, businessID, id uuid.UUID) (db.Subscription, bool, error) {
	s, err := r.q.ResumeSubscription(ctx, db.ResumeSubscriptionParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Subscription{}, false, nil // not paused — no row updated
	}
	return s, err == nil, err
}
func (r *pgRepo) ScheduleCancel(ctx context.Context, businessID, id uuid.UUID) (db.Subscription, error) {
	return r.q.ScheduleSubscriptionCancel(ctx, db.ScheduleSubscriptionCancelParams{ID: id, BusinessID: businessID})
}
func (r *pgRepo) ListDue(ctx context.Context, now time.Time, limit int32) ([]db.Subscription, error) {
	return r.q.ListDueSubscriptions(ctx, db.ListDueSubscriptionsParams{Now: &now, Lim: limit})
}

// UpdateBillingEmail sets/clears the billing contact email (#12). found=false when the business has
// no subscription row (RETURNING yields no row).
func (r *pgRepo) UpdateBillingEmail(ctx context.Context, businessID uuid.UUID, email *string) (db.Subscription, bool, error) {
	s, err := r.q.UpdateBillingEmail(ctx, db.UpdateBillingEmailParams{BusinessID: businessID, BillingEmail: email})
	if noRows(err) {
		return db.Subscription{}, false, nil
	}
	return s, err == nil, err
}

// --- invoices ---

func (r *pgRepo) ListInvoices(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.Invoice, error) {
	return r.q.ListInvoicesForBusiness(ctx, db.ListInvoicesForBusinessParams{BusinessID: businessID, Lim: limit})
}
func (r *pgRepo) InvoiceBillTo(ctx context.Context, businessID, id uuid.UUID) (string, *string, error) {
	row, err := r.q.GetInvoiceBusinessName(ctx, db.GetInvoiceBusinessNameParams{ID: id, BusinessID: businessID})
	if err != nil {
		return "", nil, err
	}
	return row.BusinessName, row.BillingEmail, nil
}

func (r *pgRepo) SetInvoicePdfRef(ctx context.Context, businessID, id uuid.UUID, ref string) error {
	_, err := r.q.SetInvoicePdfRef(ctx, db.SetInvoicePdfRefParams{PdfRef: &ref, ID: id, BusinessID: businessID})
	return err
}

func (r *pgRepo) GetInvoice(ctx context.Context, businessID, id uuid.UUID) (db.Invoice, bool, error) {
	i, err := r.q.GetInvoice(ctx, db.GetInvoiceParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Invoice{}, false, nil
	}
	return i, err == nil, err
}

// --- tx-bound ---

type txRepo struct {
	tx pgx.Tx
	q  *db.Queries
}

func (r *txRepo) Tx() pgx.Tx { return r.tx }

func (r *txRepo) Activate(ctx context.Context, id uuid.UUID, authRef, customerRef string, remainderMinor int64, pe time.Time) (db.Subscription, bool, error) {
	s, err := r.q.ActivateSubscription(ctx, db.ActivateSubscriptionParams{
		CardAuthRef: optStr(authRef), CardCustomerRef: optStr(customerRef), RemainderMinor: remainderMinor,
		CurrentPeriodEnd: &pe, ID: id,
	})
	if noRows(err) {
		return db.Subscription{}, false, nil // not pending_setup — idempotent no-op
	}
	return s, err == nil, err
}
func (r *txRepo) Renew(ctx context.Context, id uuid.UUID, pe time.Time) (db.Subscription, error) {
	return r.q.RenewSubscription(ctx, db.RenewSubscriptionParams{CurrentPeriodEnd: &pe, ID: id})
}
func (r *txRepo) ZeroRemainder(ctx context.Context, id uuid.UUID) error {
	_, err := r.q.SetSubscriptionRemainder(ctx, db.SetSubscriptionRemainderParams{RemainderMinor: 0, ID: id})
	return err
}
func (r *txRepo) ClearPendingCharge(ctx context.Context, id uuid.UUID) error {
	return r.q.SetSubscriptionPendingCharge(ctx, db.SetSubscriptionPendingChargeParams{PendingChargeRef: nil, ID: id})
}
func (r *txRepo) MarkPastDue(ctx context.Context, id uuid.UUID) (db.Subscription, error) {
	return r.q.MarkSubscriptionPastDue(ctx, id)
}
func (r *txRepo) CancelNow(ctx context.Context, id uuid.UUID) (db.Subscription, error) {
	return r.q.CancelSubscriptionNow(ctx, id)
}
func (r *txRepo) CreateInvoice(ctx context.Context, p db.CreateInvoiceParams) (db.Invoice, error) {
	return r.q.CreateInvoice(ctx, p)
}
func (r *txRepo) SetInvoiceStatus(ctx context.Context, id uuid.UUID, status string, paymentID *uuid.UUID, pdfRef *string) (db.Invoice, error) {
	return r.q.SetInvoiceStatus(ctx, db.SetInvoiceStatusParams{Status: status, PaymentID: optUUID(paymentID), PdfRef: pdfRef, ID: id})
}
func (r *txRepo) Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error {
	return outbox.Enqueue(ctx, r.tx, kind, businessID, branchID, payload)
}

// optUUID maps an optional uuid to pgtype.UUID for a nullable column.
func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

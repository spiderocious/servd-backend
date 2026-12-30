package payout

import (
	"context"
	"errors"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/money"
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

// --- accounts ---

func (r *pgRepo) CreateAccount(ctx context.Context, p db.CreatePayoutAccountParams) (db.PayoutAccount, error) {
	return r.q.CreatePayoutAccount(ctx, p)
}
func (r *pgRepo) OwnerEmail(ctx context.Context, businessID, userID uuid.UUID) (string, bool, error) {
	u, err := r.q.GetUser(ctx, db.GetUserParams{ID: userID, BusinessID: businessID})
	if noRows(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if u.Email == nil || *u.Email == "" {
		return "", false, nil
	}
	return *u.Email, true, nil
}
func (r *pgRepo) GetAccount(ctx context.Context, businessID, id uuid.UUID) (db.PayoutAccount, bool, error) {
	a, err := r.q.GetPayoutAccount(ctx, db.GetPayoutAccountParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.PayoutAccount{}, false, nil
	}
	return a, err == nil, err
}
func (r *pgRepo) ListAccounts(ctx context.Context, businessID uuid.UUID) ([]db.PayoutAccount, error) {
	return r.q.ListPayoutAccounts(ctx, businessID)
}
func (r *pgRepo) ClearDefaults(ctx context.Context, businessID uuid.UUID) error {
	return r.q.ClearDefaultPayoutAccounts(ctx, businessID)
}
func (r *pgRepo) SetDefault(ctx context.Context, businessID, id uuid.UUID) (db.PayoutAccount, error) {
	return r.q.SetPayoutAccountDefault(ctx, db.SetPayoutAccountDefaultParams{ID: id, BusinessID: businessID})
}

// --- payouts ---

func (r *pgRepo) CreatePayout(ctx context.Context, p db.CreatePayoutParams) (db.Payout, error) {
	return r.q.CreatePayout(ctx, p)
}
func (r *pgRepo) GetPayout(ctx context.Context, businessID, id uuid.UUID) (db.Payout, bool, error) {
	p, err := r.q.GetPayout(ctx, db.GetPayoutParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Payout{}, false, nil
	}
	return p, err == nil, err
}
func (r *pgRepo) Approve(ctx context.Context, businessID, id, approvedBy uuid.UUID) (db.Payout, bool, error) {
	p, err := r.q.ApprovePayout(ctx, db.ApprovePayoutParams{
		ApprovedBy: pgtype.UUID{Bytes: approvedBy, Valid: approvedBy != uuid.Nil}, ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Payout{}, false, nil // not in requested state
	}
	return p, err == nil, err
}
func (r *pgRepo) Reject(ctx context.Context, businessID, id, approvedBy uuid.UUID, reason string) (db.Payout, bool, error) {
	var rp *string
	if reason != "" {
		rp = &reason
	}
	p, err := r.q.RejectPayout(ctx, db.RejectPayoutParams{
		ApprovedBy: pgtype.UUID{Bytes: approvedBy, Valid: true}, FailureReason: rp, ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Payout{}, false, nil
	}
	return p, err == nil, err
}
func (r *pgRepo) Requeue(ctx context.Context, businessID, id uuid.UUID) (db.Payout, bool, error) {
	p, err := r.q.RequeueFailedPayout(ctx, db.RequeueFailedPayoutParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Payout{}, false, nil // not in failed state
	}
	return p, err == nil, err
}
func (r *pgRepo) ListPayouts(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.Payout, error) {
	return r.q.ListPayouts(ctx, db.ListPayoutsParams{BusinessID: businessID, Lim: limit})
}
func (r *pgRepo) ListApproved(ctx context.Context, limit int32) ([]db.Payout, error) {
	return r.q.ListApprovedPayouts(ctx, limit)
}
func (r *pgRepo) ListProcessing(ctx context.Context, limit int32) ([]db.Payout, error) {
	return r.q.ListProcessingPayouts(ctx, limit)
}
func (r *pgRepo) SetProviderRef(ctx context.Context, id uuid.UUID, providerRef string) error {
	return r.q.SetPayoutProviderRef(ctx, db.SetPayoutProviderRefParams{ProviderRef: &providerRef, ID: id})
}
func (r *pgRepo) MarkCompleted(ctx context.Context, id uuid.UUID, providerRef, receipt *string) (db.Payout, error) {
	return r.q.MarkPayoutCompleted(ctx, db.MarkPayoutCompletedParams{ProviderRef: providerRef, ReceiptPdf: receipt, ID: id})
}
func (r *pgRepo) MarkFailed(ctx context.Context, id uuid.UUID, reason string) (db.Payout, error) {
	var rp *string
	if reason != "" {
		rp = &reason
	}
	return r.q.MarkPayoutFailed(ctx, db.MarkPayoutFailedParams{FailureReason: rp, ID: id})
}

// --- tx-bound ---

type txRepo struct {
	tx pgx.Tx
	q  *db.Queries
}

func (r *txRepo) Tx() pgx.Tx { return r.tx }

func (r *txRepo) LockBusinessLedger(ctx context.Context, businessID uuid.UUID) error {
	// Sprint 015: lock the business AVAILABLE wallet (the one a payout draws from), so two concurrent
	// holds for the same business serialise on it. Keyed by owner+kind+currency, so the lock holds even
	// before the wallet row id is known (the payout draws from NGN available).
	return r.q.LockOwnerWallet(ctx, db.LockOwnerWalletParams{
		OwnerType: wallet.OwnerBusiness, OwnerID: businessID.String(), Kind: wallet.KindAvailable, Currency: string(money.NGN),
	})
}

func (r *txRepo) AvailableInTx(ctx context.Context, businessID uuid.UUID, cur money.Currency) (money.Money, error) {
	// The available wallet is credit-grown, so its signed (debit-positive) balance is ≤0; negate to
	// present spendable funds — same convention as wallet.Reader.Available, but read in-tx so the
	// solvency check and the debit it guards see one snapshot.
	bal, err := r.q.OwnerWalletBalanceInTx(ctx, db.OwnerWalletBalanceInTxParams{
		OwnerType: wallet.OwnerBusiness, OwnerID: pgtype.UUID{Bytes: businessID, Valid: true},
		Kind: wallet.KindAvailable, Currency: string(cur),
	})
	if err != nil {
		return money.Zero(cur), err
	}
	return money.New(-bal, cur), nil
}

func (r *txRepo) FailApprovedInTx(ctx context.Context, id uuid.UUID, reason string) (bool, error) {
	var rp *string
	if reason != "" {
		rp = &reason
	}
	_, err := r.q.FailApprovedPayout(ctx, db.FailApprovedPayoutParams{FailureReason: rp, ID: id})
	if noRows(err) {
		return false, nil // no longer approved — a sibling already moved it
	}
	return err == nil, err
}

func (r *txRepo) MarkProcessing(ctx context.Context, id uuid.UUID, providerRef *string) (db.Payout, bool, error) {
	p, err := r.q.MarkPayoutProcessing(ctx, db.MarkPayoutProcessingParams{ProviderRef: providerRef, ID: id})
	if noRows(err) {
		return db.Payout{}, false, nil // not approved — already moved on (idempotent)
	}
	return p, err == nil, err
}

func (r *txRepo) Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error {
	return outbox.Enqueue(ctx, r.tx, kind, businessID, branchID, payload)
}

func (r *pgRepo) GetPin(ctx context.Context, businessID uuid.UUID) (db.PayoutPin, bool, error) {
	p, err := r.q.GetPayoutPin(ctx, businessID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.PayoutPin{}, false, nil
	}
	return p, err == nil, err
}

func (r *pgRepo) UpsertPin(ctx context.Context, businessID uuid.UUID, hash string) (db.PayoutPin, error) {
	return r.q.UpsertPayoutPin(ctx, db.UpsertPayoutPinParams{BusinessID: businessID, PinHash: hash})
}

func (r *pgRepo) UserNames(ctx context.Context, businessID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	if len(ids) == 0 {
		return out, nil
	}
	sids := make([]string, len(ids))
	for i, id := range ids {
		sids[i] = id.String()
	}
	rows, err := r.q.UserNamesByIDs(ctx, db.UserNamesByIDsParams{BusinessID: businessID, Ids: sids})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = row.Name
	}
	return out, nil
}

func (r *pgRepo) ManagersCanRequest(ctx context.Context, businessID uuid.UUID) (bool, error) {
	return r.q.ManagersCanRequestPayouts(ctx, businessID)
}

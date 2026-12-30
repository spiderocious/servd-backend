package wallet

import (
	"context"
	"errors"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Reader answers balance questions over the wallet ledger — the Finance/Payouts screens and the admin
// money views are these views, never stored sums (folded from platform/ledger.Reader). Reads on the
// pool (no tx needed).
type Reader struct {
	pool DBTX
}

// DBTX is the minimal pool surface the reader needs (pgxpool.Pool satisfies it). Kept narrow so the
// reader can also run against a tx in a test.
type DBTX interface {
	db.DBTX
}

// NewReader builds the balance reader over a pool.
func NewReader(pool DBTX) *Reader { return &Reader{pool: pool} }

// Balance returns ONE wallet's SPENDABLE balance as a positive Money. Credit-grown wallets (available,
// pending, fee_revenue, …) store a signed balance ≤ 0 under the debit-positive convention; we negate
// to present "how much is in the pot". An external/clearing wallet can read negative — the caller
// decides how to show it; this returns the raw spendable (negated-signed) value.
func (r *Reader) Balance(ctx context.Context, walletID uuid.UUID, cur money.Currency) (money.Money, error) {
	signed, err := db.New(r.pool).WalletBalanceMinor(ctx, walletID)
	if err != nil {
		return money.Zero(cur), err
	}
	return money.New(-signed, cur), nil
}

// OwnerBalance returns an owner's spendable balance for a kind as positive Money — the common "what is
// in the restaurant's available/pending wallet" read. Zero when the wallet doesn't exist yet.
func (r *Reader) OwnerBalance(ctx context.Context, owner Owner, kind string, cur money.Currency) (money.Money, error) {
	q := db.New(r.pool)
	var w db.Wallet
	var err error
	if owner.IsPlatform() {
		w, err = q.GetPlatformWallet(ctx, db.GetPlatformWalletParams{Kind: kind, Currency: string(cur)})
	} else {
		w, err = q.GetBusinessWallet(ctx, db.GetBusinessWalletParams{
			OwnerType: owner.Type, OwnerID: ownerIDArg(owner), Kind: kind, Currency: string(cur),
		})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return money.Zero(cur), nil // no wallet yet ⇒ 0, not an error
	}
	if err != nil {
		return money.Zero(cur), err
	}
	return r.Balance(ctx, w.ID, cur)
}

// Available is the restaurant's withdrawable balance — the number a payout draws from (the old
// ledger.Reader.Available, now a wallet read). Zero when the wallet is absent.
func (r *Reader) Available(ctx context.Context, businessID uuid.UUID, cur money.Currency) (money.Money, error) {
	return r.OwnerBalance(ctx, Business(businessID), KindAvailable, cur)
}

// Pending is the restaurant's "In settlement" balance (card funds still clearing).
func (r *Reader) Pending(ctx context.Context, businessID uuid.UUID, cur money.Currency) (money.Money, error) {
	return r.OwnerBalance(ctx, Business(businessID), KindPending, cur)
}

// OwnerWallet is a wallet row + its spendable balance, for the owner/admin views.
type OwnerWallet struct {
	Wallet    db.Wallet
	Spendable money.Money
}

// ListForOwner returns every wallet an owner holds with its spendable balance (the owner Finance view).
func (r *Reader) ListForOwner(ctx context.Context, owner Owner, cur money.Currency) ([]OwnerWallet, error) {
	q := db.New(r.pool)
	rows, err := q.ListWalletsForOwner(ctx, db.ListWalletsForOwnerParams{
		OwnerType: owner.Type, OwnerID: ownerIDArg(owner),
	})
	if err != nil {
		return nil, err
	}
	return r.withBalances(ctx, rows, cur)
}

// ListPlatform returns all of Servd's own wallets with balances (the admin money overview).
func (r *Reader) ListPlatform(ctx context.Context, cur money.Currency) ([]OwnerWallet, error) {
	rows, err := db.New(r.pool).ListPlatformWallets(ctx)
	if err != nil {
		return nil, err
	}
	return r.withBalances(ctx, rows, cur)
}

func (r *Reader) withBalances(ctx context.Context, rows []db.Wallet, cur money.Currency) ([]OwnerWallet, error) {
	out := make([]OwnerWallet, 0, len(rows))
	for _, w := range rows {
		bal, err := r.Balance(ctx, w.ID, cur)
		if err != nil {
			return nil, err
		}
		out = append(out, OwnerWallet{Wallet: w, Spendable: bal})
	}
	return out, nil
}

// ImbalanceCount reports how many journals don't sum to zero (must always be 0). The worker polls it
// onto the servd_wallet_imbalance gauge.
func (r *Reader) ImbalanceCount(ctx context.Context) (int64, error) {
	return db.New(r.pool).WalletImbalanceCount(ctx)
}

// AutoPayoutCandidate is a business whose available wallet has automatic payouts enabled, with its
// current spendable balance + the parsed auto-payout policy. The worker's RunAutoPayouts consumes these.
type AutoPayoutCandidate struct {
	WalletID   uuid.UUID
	BusinessID uuid.UUID
	Currency   money.Currency
	Spendable  money.Money
	Policy     AutoPayout
}

// ListAutoPayouts returns every business with automatic payouts switched on, their spendable balance
// and policy (sprint 015 §8). A wallet whose scheme can't be parsed, or whose policy has no account, is
// skipped — a malformed scheme must never fire a payout to nowhere.
func (r *Reader) ListAutoPayouts(ctx context.Context, cur money.Currency) ([]AutoPayoutCandidate, error) {
	rows, err := db.New(r.pool).ListAutoPayoutWallets(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]AutoPayoutCandidate, 0, len(rows))
	for _, row := range rows {
		if !row.BusinessID.Valid {
			continue
		}
		pol := SchemeAutoPayout(row.Scheme)
		if pol == nil || !pol.Enabled || pol.AccountID == "" {
			continue
		}
		out = append(out, AutoPayoutCandidate{
			WalletID:   row.WalletID,
			BusinessID: uuid.UUID(row.BusinessID.Bytes),
			Currency:   money.Currency(row.Currency),
			Spendable:  money.New(-row.SignedBalance, money.Currency(row.Currency)), // credit-grown → negate
			Policy:     *pol,
		})
	}
	return out, nil
}

// SumRefundedForPayment is the cumulative already-refunded minor for a payment (the refund path's
// over-refund guard). Reads committed refund journals' debit lines on the business pending/available.
func (r *Reader) SumRefundedForPayment(ctx context.Context, tx pgx.Tx, paymentID uuid.UUID) (int64, error) {
	return db.New(tx).SumRefundedMinorForWalletPayment(ctx, pgtype.UUID{Bytes: paymentID, Valid: true})
}

// MarkAutoPayoutRan stamps the period (Lagos day) an automatic payout was created for, so the worker
// creates at most one per period.
func (r *Reader) MarkAutoPayoutRan(ctx context.Context, walletID uuid.UUID, period string) error {
	return db.New(r.pool).SetWalletAutoPayoutLastPeriod(ctx, db.SetWalletAutoPayoutLastPeriodParams{
		WalletID: walletID, Period: period,
	})
}

// AutoPayoutMin is the business's configured minimum payout (minor units); 0 when none is set.
// It applies to manual and automatic payouts alike.
func (r *Reader) AutoPayoutMin(ctx context.Context, businessID uuid.UUID, cur money.Currency) (int64, error) {
	w, err := db.New(r.pool).GetBusinessWallet(ctx, db.GetBusinessWalletParams{
		OwnerType: OwnerBusiness, OwnerID: ownerIDArg(Business(businessID)), Kind: KindAvailable, Currency: string(cur),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if pol := SchemeAutoPayout(w.Scheme); pol != nil {
		return pol.MinAmountMinor, nil
	}
	return 0, nil
}

package ledger

import (
	"context"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Reader answers balance questions over the ledger — the Finance + Payouts screens are these views,
// never stored sums (RFC §6d.iv). It reads on the pool (no tx needed).
type Reader struct {
	pool *pgxpool.Pool
}

func NewReader(pool *pgxpool.Pool) *Reader { return &Reader{pool: pool} }

// Balances returns a business's per-kind signed balances in minor units. "available" and the other
// credit-grown accounts come back negative under the debit-positive convention; callers that show
// them to a user flip the sign via Net/Available helpers below.
func (r *Reader) Balances(ctx context.Context, businessID uuid.UUID) (map[string]int64, error) {
	rows, err := db.New(r.pool).BusinessBalancesByKind(ctx, businessID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, row := range rows {
		out[row.Kind] = row.Balance
	}
	return out, nil
}

// Available is the funds a restaurant can be paid out, as a positive Money. The available account is
// credit-grown, so its signed balance is ≤0; we negate to present it.
func (r *Reader) Available(ctx context.Context, businessID uuid.UUID, cur money.Currency) (money.Money, error) {
	bals, err := r.Balances(ctx, businessID)
	if err != nil {
		return money.Zero(cur), err
	}
	return money.New(-bals[AccountAvailable], cur), nil
}

// ImbalanceCount reports how many journals don't sum to zero (must always be 0). The worker polls
// this onto the servd_ledger_imbalance gauge (RFC §6d.iii).
func (r *Reader) ImbalanceCount(ctx context.Context) (int64, error) {
	return db.New(r.pool).GlobalImbalanceCount(ctx)
}

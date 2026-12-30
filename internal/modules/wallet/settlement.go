package wallet

import (
	"context"
	"log/slog"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultCardClearingWindow is how long a card sale's net sits in a business `pending` wallet before
// the sweep clears it to `available` (sprint 015 §8). Transfer + cash never enter pending, so they
// have no window. Tunable per-wallet via scheme.clearing_window.card against the live PSP.
const DefaultCardClearingWindow = 24 * time.Hour

// Sweeper runs the settlement pass: it clears matured card funds from every business `pending` wallet
// to its `available` wallet (sprint 015 §8). It owns a pool (to begin its own txs) and the posting
// engine. The worker ticks RunSweep; each matured wallet gets one balanced settlement journal.
type Sweeper struct {
	pool   *pgxpool.Pool
	engine *Engine
	window time.Duration
	log    *slog.Logger
}

// NewSweeper builds the settlement sweeper. window is the card clearing window (DefaultCardClearingWindow
// when zero).
func NewSweeper(pool *pgxpool.Pool, window time.Duration, log *slog.Logger) *Sweeper {
	if window <= 0 {
		window = DefaultCardClearingWindow
	}
	return &Sweeper{pool: pool, engine: NewEngine(), window: window, log: log}
}

// RunSweep clears up to `batch` business pending wallets whose matured funds (credited before now −
// window) have not yet been swept. Returns the number of wallets swept. Each is its own tx + journal,
// idempotent on a per-day settle key so a double-tick never double-sweeps. A single wallet's failure is
// logged and the loop continues — a bad row never strands the rest.
func (s *Sweeper) RunSweep(ctx context.Context, batch int32) (int, error) {
	cutoff := time.Now().Add(-s.window)
	rows, err := db.New(s.pool).PendingToSweep(ctx, db.PendingToSweepParams{Cutoff: cutoff, RowLimit: batch})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		if r.MaturedMinor <= 0 {
			continue
		}
		if err := s.sweepOne(ctx, r, cutoff); err != nil {
			logging.FromContext(ctx, s.log).Error("settlement sweep failed",
				"wallet", r.WalletID.String(), "matured", r.MaturedMinor, "err", err.Error())
			continue
		}
		n++
	}
	return n, nil
}

// sweepOne posts one settlement journal (Debit pending / Credit available) for the matured amount of a
// business, in its own tx. The idempotency key buckets by UTC day so repeated ticks within a day don't
// re-sweep the same cutoff window, while a new day's matured funds get their own journal. The business
// wallet is locked first so a concurrent refund/payout on the same business can't race the sweep.
func (s *Sweeper) sweepOne(ctx context.Context, r db.PendingToSweepRow, cutoff time.Time) error {
	businessID := uuid.UUID(r.BusinessID.Bytes)
	if !r.BusinessID.Valid {
		return nil // a pending wallet with no business owner shouldn't exist; skip defensively
	}
	cur := money.Currency(r.Currency)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Lock the business pending wallet so a concurrent debit (refund) is serialised with the sweep.
	if err := db.New(tx).LockOwnerWallet(ctx, db.LockOwnerWalletParams{
		OwnerType: OwnerBusiness, OwnerID: businessID.String(), Kind: KindPending, Currency: string(cur),
	}); err != nil {
		return err
	}

	amt := money.New(r.MaturedMinor, cur)
	biz := Business(businessID)
	// The matured amount already SUBTRACTS every prior debit on the pending wallet (prior sweeps +
	// refunds — see PendingToSweep), so a re-run computes only the newly-matured remainder and can
	// never double-sweep the same money. The idempotency key is therefore just unique per execution
	// (a fresh id), guarding only an accidental in-tx retry of this exact post — not day-bucketing,
	// which would wrongly skip funds that matured between two ticks on the same day.
	key := "settle:" + uuid.NewString()
	if _, err := s.engine.Post(ctx, tx, Spec{
		BusinessID: businessID, Kind: JKindSettlement, IdempotencyKey: key,
		Memo: "settlement sweep",
		Lines: []Entry{
			Debit(biz, KindPending, amt),
			Credit(biz, KindAvailable, amt),
		},
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

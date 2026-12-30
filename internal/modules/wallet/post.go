package wallet

import (
	"context"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Package-level Post mirrors the old ledger.Post call shape so the money modules (payment, payout,
// subscription) read naturally: `wallet.Post(ctx, tx, wallet.Spec{…})`. It runs on a shared stateless
// engine — the engine holds no state, so a package singleton is safe and avoids threading an *Engine
// through every service. (A test or a caller that wants an explicit engine can still use NewEngine.)
var defaultEngine = NewEngine()

// Post writes a balanced cross-wallet journal inside tx (see Engine.Post). Idempotent on the spec key.
func Post(ctx context.Context, tx pgx.Tx, spec Spec) (Posted, error) {
	return defaultEngine.Post(ctx, tx, spec)
}

// Ensure gets-or-creates a wallet inside tx (see Engine.Ensure). Rarely needed directly — Post ensures
// each line's wallet — but exposed for a caller that wants a wallet's id/account-number up front (e.g.
// a lock before a solvency-sensitive payout post).
func Ensure(ctx context.Context, tx pgx.Tx, owner Owner, kind string, cur money.Currency) (db.Wallet, error) {
	return defaultEngine.Ensure(ctx, tx, owner, kind, cur)
}

// Lock takes the per-wallet advisory lock (the overdraw guard) inside tx. Pair it with a solvency read
// + a debit post in the same tx so two concurrent holds on one wallet serialise.
func Lock(ctx context.Context, tx pgx.Tx, walletID uuid.UUID) error {
	return db.New(tx).LockWallet(ctx, walletID.String())
}

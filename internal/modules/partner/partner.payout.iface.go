package partner

import (
	"context"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// PayoutRepository is the partner-payout datastore seam (accounts, payout requests, PIN, cooldown).
type PayoutRepository interface {
	CreateAccount(ctx context.Context, partnerID uuid.UUID, bankCode, accountNumber, accountName string, verified, isDefault bool) (db.PartnerPayoutAccount, error)
	ListAccounts(ctx context.Context, partnerID uuid.UUID) ([]db.PartnerPayoutAccount, error)
	GetAccount(ctx context.Context, partnerID, id uuid.UUID) (db.PartnerPayoutAccount, bool, error)
	DefaultAccount(ctx context.Context, partnerID uuid.UUID) (db.PartnerPayoutAccount, bool, error)
	SetDefaultAccount(ctx context.Context, partnerID, id uuid.UUID) error

	CreatePayout(ctx context.Context, partnerID uuid.UUID, accountID *uuid.UUID, amountMinor int64, currency, idempotencyKey string) (db.PartnerPayout, error)
	ListPayouts(ctx context.Context, partnerID uuid.UUID, limit int32) ([]db.ListPartnerPayoutsRow, error)
	SetProviderRef(ctx context.Context, payoutID uuid.UUID, ref string) error
	MarkCompleted(ctx context.Context, payoutID uuid.UUID, ref string) error
	MarkFailed(ctx context.Context, payoutID uuid.UUID) error

	GetPin(ctx context.Context, partnerID uuid.UUID) (hash string, set bool, err error)
	PinChangedAt(ctx context.Context, partnerID uuid.UUID) (changedAt time.Time, set bool, err error)
	UpsertPin(ctx context.Context, partnerID uuid.UUID, hash string) error

	TouchCooldown(ctx context.Context, partnerID uuid.UUID) error
	Cooldown(ctx context.Context, partnerID uuid.UUID) (changedAt interface{}, set bool, err error)

	GetAutoPayout(ctx context.Context, partnerID uuid.UUID) (cfg AutoPayoutRow, set bool, err error)
	UpsertAutoPayout(ctx context.Context, partnerID uuid.UUID, cfg AutoPayoutRow) error

	// Tx runs fn inside a pgx tx (for the balanced wallet hold + payout-row write).
	Tx(ctx context.Context, fn func(tx pgx.Tx) error) error
}

// PayoutProviderResolver hands back the globally-selected payment provider (same seam the business
// payout uses). Transfers run through it.
type PayoutProviderResolver interface {
	Payment(ctx context.Context) (providers.PaymentProvider, error)
}

// PayoutBalances reads a partner's available earnings for the request-amount check.
type PayoutBalances interface {
	OwnerAvailable(ctx context.Context, partnerID uuid.UUID, cur money.Currency) (money.Money, error)
}

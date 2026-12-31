package partner

import (
	"context"
	"errors"
	"time"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgPayoutRepo struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

// NewPayoutRepo builds the partner-payout Repository.
func NewPayoutRepo(pool *pgxpool.Pool) PayoutRepository {
	return &pgPayoutRepo{pool: pool, q: db.New(pool)}
}

func pNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func (r *pgPayoutRepo) CreateAccount(ctx context.Context, partnerID uuid.UUID, bankCode, accountNumber, accountName string, verified, isDefault bool) (db.PartnerPayoutAccount, error) {
	return r.q.CreatePartnerPayoutAccount(ctx, db.CreatePartnerPayoutAccountParams{
		PartnerID: partnerID, BankCode: bankCode, AccountNumber: accountNumber, AccountName: accountName,
		Verified: verified, IsDefault: isDefault,
	})
}

func (r *pgPayoutRepo) ListAccounts(ctx context.Context, partnerID uuid.UUID) ([]db.PartnerPayoutAccount, error) {
	return r.q.ListPartnerPayoutAccounts(ctx, partnerID)
}

func (r *pgPayoutRepo) GetAccount(ctx context.Context, partnerID, id uuid.UUID) (db.PartnerPayoutAccount, bool, error) {
	a, err := r.q.GetPartnerPayoutAccount(ctx, db.GetPartnerPayoutAccountParams{ID: id, PartnerID: partnerID})
	if pNoRows(err) {
		return db.PartnerPayoutAccount{}, false, nil
	}
	return a, err == nil, err
}

func (r *pgPayoutRepo) DefaultAccount(ctx context.Context, partnerID uuid.UUID) (db.PartnerPayoutAccount, bool, error) {
	a, err := r.q.GetDefaultPartnerPayoutAccount(ctx, partnerID)
	if pNoRows(err) {
		return db.PartnerPayoutAccount{}, false, nil
	}
	return a, err == nil, err
}

func (r *pgPayoutRepo) SetDefaultAccount(ctx context.Context, partnerID, id uuid.UUID) error {
	// clear then set, inside a tx, so exactly one default survives.
	return r.Tx(ctx, func(tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if err := q.ClearPartnerDefaultAccounts(ctx, partnerID); err != nil {
			return err
		}
		if err := q.SetPartnerDefaultAccount(ctx, db.SetPartnerDefaultAccountParams{ID: id, PartnerID: partnerID}); err != nil {
			return err
		}
		return q.TouchPartnerCooldown(ctx, partnerID)
	})
}

func (r *pgPayoutRepo) CreatePayout(ctx context.Context, partnerID uuid.UUID, accountID *uuid.UUID, amountMinor int64, currency, idempotencyKey string) (db.PartnerPayout, error) {
	var acc pgtype.UUID
	if accountID != nil {
		acc = pgtype.UUID{Bytes: *accountID, Valid: true}
	}
	return r.q.CreatePartnerPayout(ctx, db.CreatePartnerPayoutParams{
		PartnerID: partnerID, PayoutAccountID: acc, AmountMinor: amountMinor, Currency: currency,
		Status: "processing", IdempotencyKey: idempotencyKey,
	})
}

func (r *pgPayoutRepo) ListPayouts(ctx context.Context, partnerID uuid.UUID, limit int32) ([]db.ListPartnerPayoutsRow, error) {
	return r.q.ListPartnerPayouts(ctx, db.ListPartnerPayoutsParams{PartnerID: partnerID, Lim: limit})
}

func (r *pgPayoutRepo) SetProviderRef(ctx context.Context, payoutID uuid.UUID, ref string) error {
	return r.q.SetPartnerPayoutProviderRef(ctx, db.SetPartnerPayoutProviderRefParams{ID: payoutID, ProviderRef: &ref})
}

func (r *pgPayoutRepo) MarkCompleted(ctx context.Context, payoutID uuid.UUID, ref string) error {
	var pr *string
	if ref != "" {
		pr = &ref
	}
	return r.q.MarkPartnerPayoutCompleted(ctx, db.MarkPartnerPayoutCompletedParams{ID: payoutID, ProviderRef: pr})
}

func (r *pgPayoutRepo) MarkFailed(ctx context.Context, payoutID uuid.UUID) error {
	return r.q.MarkPartnerPayoutFailed(ctx, payoutID)
}

func (r *pgPayoutRepo) GetPin(ctx context.Context, partnerID uuid.UUID) (string, bool, error) {
	h, err := r.q.GetPartnerPin(ctx, partnerID)
	if pNoRows(err) {
		return "", false, nil
	}
	return h, err == nil, err
}

func (r *pgPayoutRepo) PinChangedAt(ctx context.Context, partnerID uuid.UUID) (time.Time, bool, error) {
	t, err := r.q.GetPartnerPinMeta(ctx, partnerID)
	if pNoRows(err) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return t, true, nil
}

func (r *pgPayoutRepo) UpsertPin(ctx context.Context, partnerID uuid.UUID, hash string) error {
	return r.q.UpsertPartnerPin(ctx, db.UpsertPartnerPinParams{PartnerID: partnerID, PinHash: hash})
}

func (r *pgPayoutRepo) TouchCooldown(ctx context.Context, partnerID uuid.UUID) error {
	return r.q.TouchPartnerCooldown(ctx, partnerID)
}

func (r *pgPayoutRepo) Cooldown(ctx context.Context, partnerID uuid.UUID) (interface{}, bool, error) {
	t, err := r.q.GetPartnerCooldown(ctx, partnerID)
	if pNoRows(err) {
		return nil, false, nil
	}
	return t, err == nil, err
}

func (r *pgPayoutRepo) Tx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *pgPayoutRepo) GetAutoPayout(ctx context.Context, partnerID uuid.UUID) (AutoPayoutRow, bool, error) {
	row, err := r.q.GetPartnerAutoPayout(ctx, partnerID)
	if pNoRows(err) {
		return AutoPayoutRow{Frequency: "monthly", AlertsEnabled: true}, false, nil
	}
	if err != nil {
		return AutoPayoutRow{}, false, err
	}
	return AutoPayoutRow{
		Enabled:       row.Enabled,
		Frequency:     row.Frequency,
		MinMinor:      row.MinAmountMinor,
		AlertsEnabled: row.AlertsEnabled,
	}, true, nil
}

func (r *pgPayoutRepo) UpsertAutoPayout(ctx context.Context, partnerID uuid.UUID, a AutoPayoutRow) error {
	return r.q.UpsertPartnerAutoPayout(ctx, db.UpsertPartnerAutoPayoutParams{
		PartnerID: partnerID, Enabled: a.Enabled, Frequency: a.Frequency,
		MinAmountMinor: a.MinMinor, AlertsEnabled: a.AlertsEnabled,
	})
}

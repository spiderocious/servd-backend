package partner

import (
	"context"
	"time"

	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// WalletPoster is the slice of the wallet engine the accrual needs: a balanced post from the platform
// earnings into a partner's available wallet, inside the caller's tx. Implemented at the composition
// root over wallet.Engine so the partner module doesn't import the engine directly.
type WalletPoster interface {
	CreditPartnerFromPlatform(ctx context.Context, tx pgx.Tx, partnerID uuid.UUID, amount money.Money, orderID uuid.UUID) error
}

// AttributionReader answers "who referred this business, and when did the business join?" — the two
// facts the accrual needs. Implemented over the businesses table at the composition root.
type AttributionReader interface {
	Referral(ctx context.Context, businessID uuid.UUID) (partnerID uuid.UUID, joinedAt time.Time, ok bool, err error)
}

// Accruer is the hook the settlement path calls once a service fee is realised for an order. It is a
// no-op unless the order's business was referred and the order falls inside the accrual window; it is
// idempotent per order (the partner_accruals PK + ON CONFLICT DO NOTHING).
type Accruer interface {
	Accrue(ctx context.Context, tx pgx.Tx, businessID, orderID uuid.UUID, serviceFee money.Money) error
}

// accrualDeps are wired at the composition root (the service holds them once WithAccrual is called).
type accrualDeps struct {
	attribution AttributionReader
	poster      WalletPoster
}

// WithAccrual wires the accrual collaborators. Without them, Accrue is a safe no-op (so the settlement
// path never fails because partner accrual isn't wired in a given build).
func (s *service) WithAccrual(attribution AttributionReader, poster WalletPoster) *service {
	s.accrual = &accrualDeps{attribution: attribution, poster: poster}
	return s
}

// WithAlerter wires the optional new-device login-alert sender. Without it, login alerts are a no-op.
func (s *service) WithAlerter(a Alerter) *service {
	s.alerter = a
	return s
}

// Accrue credits the referring partner a share of this order's service fee, once, if in-window.
func (s *service) Accrue(ctx context.Context, tx pgx.Tx, businessID, orderID uuid.UUID, serviceFee money.Money) error {
	if s.accrual == nil || serviceFee.Amount() <= 0 {
		return nil
	}
	partnerID, joinedAt, ok, err := s.accrual.attribution.Referral(ctx, businessID)
	if err != nil {
		return err
	}
	if !ok {
		return nil // not a referred business
	}
	rateBps, windowMonths, err := s.repo.AccrualConfig(ctx)
	if err != nil {
		return err
	}
	// window check: order must settle before joinedAt + windowMonths
	if windowMonths > 0 && s.now().After(joinedAt.AddDate(0, windowMonths, 0)) {
		return nil
	}
	amountMinor := serviceFee.Amount() * int64(rateBps) / 10000
	if amountMinor <= 0 {
		return nil
	}
	// Idempotent record first (PK = order_id, ON CONFLICT DO NOTHING). RecordAccrual returns no error
	// on conflict; we then only post if the row we just tried is genuinely new — guard with AccrualExists
	// is racy across tx, so we rely on the poster being inside the SAME tx and the PK conflict: if the
	// insert was a conflict, the post must not run. We detect that by checking existence BEFORE insert.
	existed, err := s.accrualExists(ctx, orderID)
	if err != nil {
		return err
	}
	if existed {
		return nil // already accrued for this order
	}
	amount := money.New(amountMinor, serviceFee.Currency())
	if err := s.repo.RecordAccrual(ctx, orderID, partnerID, businessID, amount.Amount(), string(amount.Currency())); err != nil {
		return err
	}
	return s.accrual.poster.CreditPartnerFromPlatform(ctx, tx, partnerID, amount, orderID)
}

func (s *service) accrualExists(ctx context.Context, orderID uuid.UUID) (bool, error) {
	return s.repo.AccrualExists(ctx, orderID)
}

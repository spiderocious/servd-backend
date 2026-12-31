package partner

import (
	"context"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// Repository is the datastore seam for partners (entity, referral codes, attribution, accrual config +
// bookkeeping). Pure data access.
type Repository interface {
	CreatePartner(ctx context.Context, email, name, work string) (db.Partner, error)
	GetPartner(ctx context.Context, id uuid.UUID) (db.Partner, bool, error)
	GetPartnerByEmail(ctx context.Context, email string) (db.Partner, bool, error)
	UpdateProfile(ctx context.Context, id uuid.UUID, name, work string) (db.Partner, error)
	Close(ctx context.Context, id uuid.UUID) error

	CreateReferralCode(ctx context.Context, code string, partnerID uuid.UUID) error
	ActiveReferralCode(ctx context.Context, partnerID uuid.UUID) (string, bool, error)
	referralCode(ctx context.Context, code string) (referralLookup, error)
	attribute(ctx context.Context, businessID, partnerID uuid.UUID) error

	ListRestaurants(ctx context.Context, partnerID uuid.UUID) ([]db.ListPartnerRestaurantsRow, error)
	CountRestaurants(ctx context.Context, partnerID uuid.UUID) (int64, error)

	AccrualConfig(ctx context.Context) (rateBps, windowMonths int, err error)
	SetAccrualConfig(ctx context.Context, rateBps, windowMonths int) (int, int, error)
	SumLifetime(ctx context.Context, partnerID uuid.UUID) (int64, error)
	SumSince(ctx context.Context, partnerID uuid.UUID, since interface{}) (int64, error)

	AccrualExists(ctx context.Context, orderID uuid.UUID) (bool, error)
	RecordAccrual(ctx context.Context, orderID, partnerID uuid.UUID, amountMinor int64, currency string) error
}

// referralLookup is the result of resolving a referral code to its partner.
type referralLookup struct {
	partnerID uuid.UUID
	ok        bool
}

// Tokens mints an aud:partner access token (implemented in the composition root over auth.Issuer).
type Tokens interface {
	MintPartner(partnerID uuid.UUID) (token string, expiresAtUnix int64, err error)
}

// Challenge is the OTP store (shared auth.OTPStore): issue + verify a login code by a stable id.
type Challenge interface {
	Issue(ctx context.Context, id string) (code string, err error)
	Verify(ctx context.Context, id, code string) error
}

// Sender delivers the login OTP by email (shared with the admin console).
type Sender interface {
	SendOTP(ctx context.Context, email, code string) error
}

// Balances reads a partner's earnings-wallet available balance (the wallet module's Reader).
type Balances interface {
	OwnerAvailable(ctx context.Context, partnerID uuid.UUID, cur money.Currency) (money.Money, error)
}

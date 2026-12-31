package partner

import (
	"context"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// ProfileFields is the set of editable partner profile fields a Settings → Profile save writes.
type ProfileFields struct {
	Name      string
	Work      string
	LegalName string
	Phone     string
	Address   string
}

// Repository is the datastore seam for partners (entity, referral codes, attribution, accrual config +
// bookkeeping). Pure data access.
type Repository interface {
	CreatePartner(ctx context.Context, email, name, work string) (db.Partner, error)
	GetPartner(ctx context.Context, id uuid.UUID) (db.Partner, bool, error)
	GetPartnerByEmail(ctx context.Context, email string) (db.Partner, bool, error)
	UpdateProfile(ctx context.Context, id uuid.UUID, fields ProfileFields) (db.Partner, error)
	SetLogo(ctx context.Context, id uuid.UUID, url string) error
	SetLoginAlerts(ctx context.Context, id uuid.UUID, enabled bool) error
	Close(ctx context.Context, id uuid.UUID) error

	// 2FA (TOTP)
	GetCredentials(ctx context.Context, partnerID uuid.UUID) (db.PartnerCredential, bool, error)
	StageTotpSecret(ctx context.Context, partnerID uuid.UUID, secret string) error
	EnableTotp(ctx context.Context, partnerID uuid.UUID, backupCodes []string) error
	DisableTotp(ctx context.Context, partnerID uuid.UUID) error

	// signed-in devices (sessions)
	CreateSession(ctx context.Context, partnerID uuid.UUID, tokenHash, deviceLabel string, ip, location *string) (db.PartnerSession, error)
	ListSessions(ctx context.Context, partnerID uuid.UUID) ([]db.PartnerSession, error)
	SessionActive(ctx context.Context, tokenHash string) (bool, error)
	TouchSession(ctx context.Context, tokenHash string) error
	RevokeSession(ctx context.Context, partnerID, sessionID uuid.UUID) error
	RevokeOtherSessions(ctx context.Context, partnerID uuid.UUID, keepTokenHash string) error
	SeenDevice(ctx context.Context, partnerID uuid.UUID, deviceLabel string) (bool, error)

	CreateReferralCode(ctx context.Context, code string, partnerID uuid.UUID) error
	ActiveReferralCode(ctx context.Context, partnerID uuid.UUID) (string, bool, error)
	referralCode(ctx context.Context, code string) (referralLookup, error)
	attribute(ctx context.Context, businessID, partnerID uuid.UUID) error

	ListRestaurants(ctx context.Context, partnerID uuid.UUID) ([]db.ListPartnerRestaurantsRow, error)
	CountRestaurants(ctx context.Context, partnerID uuid.UUID) (int64, error)
	SumPaidOut(ctx context.Context, partnerID uuid.UUID) (totalMinor, count int64, err error)
	MonthlyEarnings(ctx context.Context, partnerID uuid.UUID, since time.Time) ([]db.MonthlyPartnerEarningsRow, error)

	AccrualConfig(ctx context.Context) (rateBps, windowMonths int, err error)
	SetAccrualConfig(ctx context.Context, rateBps, windowMonths int) (int, int, error)
	SumLifetime(ctx context.Context, partnerID uuid.UUID) (int64, error)
	SumSince(ctx context.Context, partnerID uuid.UUID, since interface{}) (int64, error)

	AccrualExists(ctx context.Context, orderID uuid.UUID) (bool, error)
	RecordAccrual(ctx context.Context, orderID, partnerID, businessID uuid.UUID, amountMinor int64, currency string) error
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

// Alerter sends a new-device login alert (Settings → Security "Login alerts"). Optional: when not
// wired, device tracking and the toggle still work; the email is simply not sent.
type Alerter interface {
	NewDeviceLogin(ctx context.Context, email, name, deviceLabel, location string) error
}

// SessionChecker tells the authenticator whether a bearer's session is still active (not signed out).
// Satisfied by the repo. Optional: without it, the authenticator falls back to JWT-only checks.
type SessionChecker interface {
	SessionActive(ctx context.Context, tokenHash string) (bool, error)
	TouchSession(ctx context.Context, tokenHash string) error
}

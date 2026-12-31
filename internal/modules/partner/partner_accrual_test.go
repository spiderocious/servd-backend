package partner

import (
	"context"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// stubRepo implements the full Repository interface; only the accrual-relevant methods carry logic,
// the rest panic (an unexpected call fails the test loudly).
type stubRepo struct {
	rateBps      int
	windowMonths int
	existing     map[uuid.UUID]bool
	recorded     map[uuid.UUID]int64
}

func newStubRepo(rate, window int) *stubRepo {
	return &stubRepo{rateBps: rate, windowMonths: window, existing: map[uuid.UUID]bool{}, recorded: map[uuid.UUID]int64{}}
}

func (s *stubRepo) AccrualConfig(context.Context) (int, int, error) {
	return s.rateBps, s.windowMonths, nil
}
func (s *stubRepo) AccrualExists(_ context.Context, orderID uuid.UUID) (bool, error) {
	return s.existing[orderID], nil
}
func (s *stubRepo) RecordAccrual(_ context.Context, orderID, _, _ uuid.UUID, amountMinor int64, _ string) error {
	s.existing[orderID] = true
	s.recorded[orderID] = amountMinor
	return nil
}

func (*stubRepo) CreatePartner(context.Context, string, string, string) (db.Partner, error) {
	panic("unused")
}
func (*stubRepo) GetPartner(context.Context, uuid.UUID) (db.Partner, bool, error) { panic("unused") }
func (*stubRepo) GetPartnerByEmail(context.Context, string) (db.Partner, bool, error) {
	panic("unused")
}
func (*stubRepo) UpdateProfile(context.Context, uuid.UUID, ProfileFields) (db.Partner, error) {
	panic("unused")
}
func (*stubRepo) SetLogo(context.Context, uuid.UUID, string) error      { panic("unused") }
func (*stubRepo) SetLoginAlerts(context.Context, uuid.UUID, bool) error { panic("unused") }
func (*stubRepo) GetCredentials(context.Context, uuid.UUID) (db.PartnerCredential, bool, error) {
	panic("unused")
}
func (*stubRepo) StageTotpSecret(context.Context, uuid.UUID, string) error { panic("unused") }
func (*stubRepo) EnableTotp(context.Context, uuid.UUID, []string) error    { panic("unused") }
func (*stubRepo) DisableTotp(context.Context, uuid.UUID) error             { panic("unused") }
func (*stubRepo) CreateSession(context.Context, uuid.UUID, string, string, *string, *string) (db.PartnerSession, error) {
	panic("unused")
}
func (*stubRepo) ListSessions(context.Context, uuid.UUID) ([]db.PartnerSession, error) {
	panic("unused")
}
func (*stubRepo) SessionActive(context.Context, string) (bool, error)          { panic("unused") }
func (*stubRepo) TouchSession(context.Context, string) error                   { panic("unused") }
func (*stubRepo) RevokeSession(context.Context, uuid.UUID, uuid.UUID) error    { panic("unused") }
func (*stubRepo) RevokeOtherSessions(context.Context, uuid.UUID, string) error { panic("unused") }
func (*stubRepo) SeenDevice(context.Context, uuid.UUID, string) (bool, error)  { panic("unused") }
func (*stubRepo) Close(context.Context, uuid.UUID) error                       { panic("unused") }
func (*stubRepo) CreateReferralCode(context.Context, string, uuid.UUID) error  { panic("unused") }
func (*stubRepo) ActiveReferralCode(context.Context, uuid.UUID) (string, bool, error) {
	panic("unused")
}
func (*stubRepo) referralCode(context.Context, string) (referralLookup, error) { panic("unused") }
func (*stubRepo) attribute(context.Context, uuid.UUID, uuid.UUID) error        { panic("unused") }
func (*stubRepo) ListRestaurants(context.Context, uuid.UUID) ([]db.ListPartnerRestaurantsRow, error) {
	panic("unused")
}
func (*stubRepo) CountRestaurants(context.Context, uuid.UUID) (int64, error)  { panic("unused") }
func (*stubRepo) SumPaidOut(context.Context, uuid.UUID) (int64, int64, error) { panic("unused") }
func (*stubRepo) MonthlyEarnings(context.Context, uuid.UUID, time.Time) ([]db.MonthlyPartnerEarningsRow, error) {
	panic("unused")
}
func (*stubRepo) SetAccrualConfig(context.Context, int, int) (int, int, error) { panic("unused") }
func (*stubRepo) SumLifetime(context.Context, uuid.UUID) (int64, error)        { panic("unused") }
func (*stubRepo) SumSince(context.Context, uuid.UUID, interface{}) (int64, error) {
	panic("unused")
}

type stubAttr struct {
	partnerID uuid.UUID
	joinedAt  time.Time
	ok        bool
}

func (a stubAttr) Referral(context.Context, uuid.UUID) (uuid.UUID, time.Time, bool, error) {
	return a.partnerID, a.joinedAt, a.ok, nil
}

type stubPoster struct{ credited map[uuid.UUID]int64 }

func (p *stubPoster) CreditPartnerFromPlatform(_ context.Context, _ pgx.Tx, _ uuid.UUID, amount money.Money, orderID uuid.UUID) error {
	p.credited[orderID] = amount.Amount()
	return nil
}

func accrualTestService(repo Repository, attr AttributionReader, poster WalletPoster, now time.Time) *service {
	s := &service{repo: repo, cur: money.NGN, now: func() time.Time { return now }}
	s.accrual = &accrualDeps{attribution: attr, poster: poster}
	return s
}

func TestReferralCodeFormat(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		c := newReferralCode()
		if len(c) != 8 {
			t.Fatalf("code %q not length 8", c)
		}
		for _, r := range c {
			if r == '0' || r == 'O' || r == '1' || r == 'I' {
				t.Fatalf("ambiguous char in %q", c)
			}
		}
		seen[c] = true
	}
	if len(seen) < 45 {
		t.Fatalf("too many collisions: %d unique of 50", len(seen))
	}
}

func TestAccrueCreditsInWindow(t *testing.T) {
	partnerID := uuid.New()
	orderID := uuid.New()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	joined := now.AddDate(0, -3, 0) // 3 months ago → inside a 12-month window

	repo := newStubRepo(2000, 12) // 20%, 12 months
	poster := &stubPoster{credited: map[uuid.UUID]int64{}}
	s := accrualTestService(repo, stubAttr{partnerID: partnerID, joinedAt: joined, ok: true}, poster, now)

	// service fee ₦1,000.00 = 100000 minor → 20% = 20000
	if err := s.Accrue(context.Background(), nil, uuid.New(), orderID, money.New(100000, money.NGN)); err != nil {
		t.Fatalf("accrue: %v", err)
	}
	if got := poster.credited[orderID]; got != 20000 {
		t.Fatalf("credited %d, want 20000", got)
	}
}

func TestAccrueSkipsOutOfWindow(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	joined := now.AddDate(0, -13, 0) // 13 months ago → past a 12-month window
	repo := newStubRepo(2000, 12)
	poster := &stubPoster{credited: map[uuid.UUID]int64{}}
	orderID := uuid.New()
	s := accrualTestService(repo, stubAttr{partnerID: uuid.New(), joinedAt: joined, ok: true}, poster, now)

	if err := s.Accrue(context.Background(), nil, uuid.New(), orderID, money.New(100000, money.NGN)); err != nil {
		t.Fatalf("accrue: %v", err)
	}
	if _, ok := poster.credited[orderID]; ok {
		t.Fatalf("should not credit out of window")
	}
}

func TestAccrueSkipsUnreferred(t *testing.T) {
	now := time.Now()
	repo := newStubRepo(2000, 12)
	poster := &stubPoster{credited: map[uuid.UUID]int64{}}
	orderID := uuid.New()
	s := accrualTestService(repo, stubAttr{ok: false}, poster, now)

	if err := s.Accrue(context.Background(), nil, uuid.New(), orderID, money.New(100000, money.NGN)); err != nil {
		t.Fatalf("accrue: %v", err)
	}
	if len(poster.credited) != 0 {
		t.Fatalf("should not credit an unreferred business")
	}
}

func TestAccrueIdempotent(t *testing.T) {
	now := time.Now()
	repo := newStubRepo(2000, 12)
	poster := &stubPoster{credited: map[uuid.UUID]int64{}}
	orderID := uuid.New()
	repo.existing[orderID] = true // already accrued
	s := accrualTestService(repo, stubAttr{partnerID: uuid.New(), joinedAt: now, ok: true}, poster, now)

	if err := s.Accrue(context.Background(), nil, uuid.New(), orderID, money.New(100000, money.NGN)); err != nil {
		t.Fatalf("accrue: %v", err)
	}
	if len(poster.credited) != 0 {
		t.Fatalf("should not re-credit an already-accrued order")
	}
}

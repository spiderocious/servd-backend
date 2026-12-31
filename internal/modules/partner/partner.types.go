package partner

import (
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// --- wire requests ---

// SignUpReq starts a partner sign-up: email + what they do + where to send money (bank handled by the
// payout add-account flow after the account exists; v1 collects name/work here).
type SignUpReq struct {
	Email           string `json:"email"`
	Name            string `json:"name"`
	WorkDescription string `json:"workDescription"`
}

// OTPStartReq / OTPVerifyReq — partner login (email → OTP), mirroring the admin console.
type OTPStartReq struct {
	Email string `json:"email"`
}
type OTPVerifyReq struct {
	Email string `json:"email"`
	Code  string `json:"code"`
}

// DeviceInfo is the signed-in-device context the controller derives from the request (User-Agent → a
// human label, client IP, optional resolved location). Threaded into login so the session is tracked.
type DeviceInfo struct {
	DeviceLabel string
	IP          *string
	Location    *string
}

// CodeReq carries a one-time / TOTP code (2FA verify + disable).
type CodeReq struct {
	Code string `json:"code"`
}

// ToggleReq is a simple on/off body (login alerts, payout alerts).
type ToggleReq struct {
	Enabled bool `json:"enabled"`
}

// LogoReq sets the partner's logo URL (the upload flow stores the object then sends its URL here).
type LogoReq struct {
	LogoUrl string `json:"logoUrl"`
}

// ProfileReq updates the partner's own profile.
type ProfileReq struct {
	Name            string `json:"name"`
	WorkDescription string `json:"workDescription"`
	LegalName       string `json:"legalName"`
	Phone           string `json:"phone"`
	Address         string `json:"address"`
}

// AccrualConfigReq is the admin edit of the accrual policy.
type AccrualConfigReq struct {
	RateBps      int `json:"rateBps"`
	WindowMonths int `json:"windowMonths"`
}

// --- wire views ---

type PartnerView struct {
	ID              string    `json:"id"`
	Email           string    `json:"email"`
	Name            string    `json:"name"`
	WorkDescription string    `json:"workDescription"`
	LegalName       string    `json:"legalName"`
	Phone           string    `json:"phone"`
	Address         string    `json:"address"`
	LogoUrl         string    `json:"logoUrl"`
	LoginAlerts     bool      `json:"loginAlerts"`
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"createdAt"`
}

type SessionView struct {
	Token     string      `json:"token"`
	ExpiresAt time.Time   `json:"expiresAt"`
	Partner   PartnerView `json:"partner"`
}

// DashboardView is the referrals dashboard: tiles + the referral link + the restaurants table + the
// monthly earnings series for the chart.
type DashboardView struct {
	Available       money.Money     `json:"available"`
	EarnedThisMonth money.Money     `json:"earnedThisMonth"`
	Lifetime        money.Money     `json:"lifetime"`
	PaidOut         money.Money     `json:"paidOut"`
	PaidOutCount    int64           `json:"paidOutCount"`
	ReferralCode    string          `json:"referralCode"`
	ReferralLink    string          `json:"referralLink"`
	RateBps         int             `json:"rateBps"`
	RestaurantCount int64           `json:"restaurantCount"`
	Restaurants     []RestaurantRow `json:"restaurants"`
	MonthlyEarnings []MonthPoint    `json:"monthlyEarnings"`
}

// MonthPoint is one bar in the earnings chart: the calendar month and the amount earned in it.
type MonthPoint struct {
	Month  time.Time   `json:"month"`
	Amount money.Money `json:"amount"`
}

// RestaurantRow is one row of the "Your restaurants" table: the business, when it joined, a stable
// display reference, the partner's earnings from it ("Your 20%"), the Servd fee that produced them,
// and a lifecycle status (setting-up | on-trial | active | ended) derived from its subscription.
type RestaurantRow struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Reference string      `json:"reference"`
	JoinedAt  time.Time   `json:"joinedAt"`
	YourShare money.Money `json:"yourShare"`
	ServdFees money.Money `json:"servdFees"`
	Status    string      `json:"status"`
}

type AccrualConfigView struct {
	RateBps      int `json:"rateBps"`
	WindowMonths int `json:"windowMonths"`
}

// --- mappers ---

func partnerToView(p db.Partner) PartnerView {
	return PartnerView{
		ID:              p.ID.String(),
		Email:           p.Email,
		Name:            p.Name,
		WorkDescription: p.WorkDescription,
		LegalName:       p.LegalName,
		Phone:           p.Phone,
		Address:         p.Address,
		LogoUrl:         p.LogoUrl,
		LoginAlerts:     p.LoginAlerts,
		Status:          p.Status,
		CreatedAt:       p.CreatedAt,
	}
}

func restaurantToRow(r db.ListPartnerRestaurantsRow, cur money.Currency, rateBps int) RestaurantRow {
	share := money.New(r.EarnedMinor, cur)
	// The Servd fee that produced this share: share ÷ rate. Guard a zero rate.
	var fees money.Money
	if rateBps > 0 {
		fees = money.New(r.EarnedMinor*10000/int64(rateBps), cur)
	} else {
		fees = money.New(0, cur)
	}
	return RestaurantRow{
		ID:        r.ID.String(),
		Name:      r.Name,
		Reference: referenceFor(r.ID),
		JoinedAt:  r.CreatedAt,
		YourShare: share,
		ServdFees: fees,
		Status:    restaurantStatus(r.SubscriptionStatus),
	}
}

// referenceFor builds a stable, human display reference for a referred restaurant from its id —
// "RF-" + the first 4 hex digits of the UUID, uppercased. Deterministic, no new storage.
func referenceFor(id uuid.UUID) string {
	s := id.String() // e.g. "7033db73-1319-..."
	return "RF-" + strings.ToUpper(s[:4])
}

// restaurantStatus maps the business's subscription status to the dashboard's lifecycle label. No
// subscription row yet (empty) = still setting up.
func restaurantStatus(sub string) string {
	switch sub {
	case "":
		return "setting-up"
	case "trialing":
		return "on-trial"
	case "active", "past_due", "paused":
		return "active"
	case "cancelled":
		return "ended"
	default:
		return "active"
	}
}

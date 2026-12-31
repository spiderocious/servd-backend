package partner

import (
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"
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

// ProfileReq updates the partner's own profile.
type ProfileReq struct {
	Name            string `json:"name"`
	WorkDescription string `json:"workDescription"`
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
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"createdAt"`
}

type SessionView struct {
	Token     string      `json:"token"`
	ExpiresAt time.Time   `json:"expiresAt"`
	Partner   PartnerView `json:"partner"`
}

// DashboardView is the referrals dashboard: tiles + the referral link + the restaurants table.
type DashboardView struct {
	Available       money.Money     `json:"available"`
	EarnedThisMonth money.Money     `json:"earnedThisMonth"`
	Lifetime        money.Money     `json:"lifetime"`
	ReferralCode    string          `json:"referralCode"`
	ReferralLink    string          `json:"referralLink"`
	RestaurantCount int64           `json:"restaurantCount"`
	Restaurants     []RestaurantRow `json:"restaurants"`
}

type RestaurantRow struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	JoinedAt time.Time `json:"joinedAt"`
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
		Status:          p.Status,
		CreatedAt:       p.CreatedAt,
	}
}

func restaurantToRow(r db.ListPartnerRestaurantsRow) RestaurantRow {
	return RestaurantRow{ID: r.ID.String(), Name: r.Name, JoinedAt: r.CreatedAt}
}

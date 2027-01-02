package partner

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// service holds the referral-partner business logic (no gin). Sign-up, OTP login (aud:partner),
// dashboard reads, profile, and the accrual policy. Accrual posting itself is a hook called by the
// settlement path (see Accrue).
type service struct {
	repo     Repository
	tokens   Tokens
	otp      Challenge
	sender   Sender
	balances Balances
	alerter  Alerter // nil = new-device login alerts are not sent (devices + toggle still work)
	linkBase string  // <linkBase>/r/<code> is the partner's referral link
	cur      money.Currency
	now      func() time.Time
	accrual  *accrualDeps // nil until WithAccrual wires it; Accrue is a no-op without it
}

// NewService builds the partner service. linkBase is the public base for referral links.
func NewService(repo Repository, tokens Tokens, otp Challenge, sender Sender, balances Balances, linkBase string) *service {
	return &service{
		repo: repo, tokens: tokens, otp: otp, sender: sender, balances: balances,
		linkBase: strings.TrimRight(linkBase, "/"), cur: money.NGN, now: time.Now,
	}
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

func otpID(id uuid.UUID) string { return "partner:" + id.String() }

// --- sign-up ---

// SignUp creates a partner, mints a referral code, and sends a login OTP. (Bank/payout account is
// added afterwards through the shared payout add-account flow.)
func (s *service) SignUp(ctx context.Context, req SignUpReq) httpx.ServiceResult[PartnerView] {
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" || !strings.Contains(email, "@") {
		return failFields[PartnerView](CodeValidation, map[string]string{"email": "Enter a valid email."})
	}
	if f := validatePartnerText(req.Name, req.WorkDescription, "", "", "", true); f != nil {
		return failFields[PartnerView](CodeValidation, f)
	}
	if _, found, err := s.repo.GetPartnerByEmail(ctx, email); err != nil {
		return persist[PartnerView]("lookup partner", err)
	} else if found {
		return fail[PartnerView](CodeEmailTaken)
	}
	p, err := s.repo.CreatePartner(ctx, email, strings.TrimSpace(req.Name), strings.TrimSpace(req.WorkDescription))
	if err != nil {
		return persist[PartnerView]("create partner", err)
	}
	// mint a referral code (retry once on the astronomically-unlikely collision)
	code := newReferralCode()
	if err := s.repo.CreateReferralCode(ctx, code, p.ID); err != nil {
		code = newReferralCode()
		if err2 := s.repo.CreateReferralCode(ctx, code, p.ID); err2 != nil {
			return persist[PartnerView]("create referral code", err2)
		}
	}
	// send the login OTP (best-effort; the code is valid in the store regardless)
	if c, err := s.otp.Issue(ctx, otpID(p.ID)); err == nil {
		_ = s.sender.SendOTP(ctx, p.Email, c)
	}
	return httpx.Ok(partnerToView(p), CodeSignedUp)
}

// --- login (email → OTP) ---

func (s *service) RequestOTP(ctx context.Context, req OTPStartReq) httpx.ServiceResult[struct{}] {
	email := strings.ToLower(strings.TrimSpace(req.Email))
	p, found, err := s.repo.GetPartnerByEmail(ctx, email)
	if err != nil {
		return persist[struct{}]("lookup partner", err)
	}
	if !found {
		// Don't reveal whether the email is a partner; pretend success.
		return httpx.Ok(struct{}{}, CodeOTPSent)
	}
	if c, err := s.otp.Issue(ctx, otpID(p.ID)); err == nil {
		_ = s.sender.SendOTP(ctx, p.Email, c)
	}
	return httpx.Ok(struct{}{}, CodeOTPSent)
}

func (s *service) VerifyOTP(ctx context.Context, req OTPVerifyReq, dev DeviceInfo) httpx.ServiceResult[SessionView] {
	email := strings.ToLower(strings.TrimSpace(req.Email))
	p, found, err := s.repo.GetPartnerByEmail(ctx, email)
	if err != nil {
		return persist[SessionView]("lookup partner", err)
	}
	if !found {
		return fail[SessionView](CodeNotPartner)
	}
	if err := s.otp.Verify(ctx, otpID(p.ID), strings.TrimSpace(req.Code)); err != nil {
		switch {
		case errors.Is(err, auth.ErrNoChallenge):
			return fail[SessionView](CodeOTPExpired)
		case errors.Is(err, auth.ErrWrongCode):
			return fail[SessionView](CodeOTPWrong)
		case errors.Is(err, auth.ErrTooManyTries):
			return fail[SessionView](CodeOTPTooMany)
		default:
			return persist[SessionView]("otp verify", err)
		}
	}
	tok, expUnix, err := s.tokens.MintPartner(p.ID)
	if err != nil {
		return persist[SessionView]("mint", err)
	}
	// Record the signed-in device (best-effort: a session write failure must not fail the login).
	label := dev.DeviceLabel
	if label == "" {
		label = "Unknown device"
	}
	if rerr := s.RecordSession(ctx, p.ID, tok, label, dev.IP, dev.Location); rerr != nil {
		// Non-fatal: the token is valid; the device list just won't include this login.
		_ = rerr
	}
	return httpx.Ok(SessionView{
		Token:     tok,
		ExpiresAt: time.Unix(expUnix, 0).UTC(),
		Partner:   partnerToView(p),
	}, CodeLoggedIn)
}

// --- authed reads ---

func (s *service) Me(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[PartnerView] {
	p, found, err := s.repo.GetPartner(ctx, partnerID)
	if err != nil {
		return persist[PartnerView]("get partner", err)
	}
	if !found {
		return fail[PartnerView](CodeNotFound)
	}
	return httpx.Ok(partnerToView(p), CodeMe)
}

func (s *service) Dashboard(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[DashboardView] {
	available, err := s.balances.OwnerAvailable(ctx, partnerID, s.cur)
	if err != nil {
		return persist[DashboardView]("partner balance", err)
	}
	lifetimeMinor, err := s.repo.SumLifetime(ctx, partnerID)
	if err != nil {
		return persist[DashboardView]("sum lifetime", err)
	}
	monthStart := startOfMonth(s.now())
	monthMinor, err := s.repo.SumSince(ctx, partnerID, monthStart)
	if err != nil {
		return persist[DashboardView]("sum month", err)
	}
	code, _, err := s.repo.ActiveReferralCode(ctx, partnerID)
	if err != nil {
		return persist[DashboardView]("referral code", err)
	}
	count, err := s.repo.CountRestaurants(ctx, partnerID)
	if err != nil {
		return persist[DashboardView]("count restaurants", err)
	}
	rateBps, _, err := s.repo.AccrualConfig(ctx)
	if err != nil {
		return persist[DashboardView]("accrual config", err)
	}
	rows, err := s.repo.ListRestaurants(ctx, partnerID)
	if err != nil {
		return persist[DashboardView]("list restaurants", err)
	}
	restaurants := make([]RestaurantRow, 0, len(rows))
	for _, r := range rows {
		restaurants = append(restaurants, restaurantToRow(r, s.cur, rateBps))
	}
	paidOutMinor, paidOutCount, err := s.repo.SumPaidOut(ctx, partnerID)
	if err != nil {
		return persist[DashboardView]("sum paid out", err)
	}
	// Chart: the trailing 12 months of earnings. date_trunc buckets are at month starts.
	chartSince := startOfMonth(s.now()).AddDate(0, -11, 0)
	monthRows, err := s.repo.MonthlyEarnings(ctx, partnerID, chartSince)
	if err != nil {
		return persist[DashboardView]("monthly earnings", err)
	}
	monthly := make([]MonthPoint, 0, len(monthRows))
	for _, m := range monthRows {
		monthly = append(monthly, MonthPoint{Month: m.Month, Amount: money.New(m.AmountMinor, s.cur)})
	}
	return httpx.Ok(DashboardView{
		Available:       available,
		EarnedThisMonth: money.New(monthMinor, s.cur),
		Lifetime:        money.New(lifetimeMinor, s.cur),
		PaidOut:         money.New(paidOutMinor, s.cur),
		PaidOutCount:    paidOutCount,
		ReferralCode:    code,
		ReferralLink:    s.referralLink(code),
		RateBps:         rateBps,
		RestaurantCount: count,
		Restaurants:     restaurants,
		MonthlyEarnings: monthly,
	}, CodeDashboard)
}

func (s *service) UpdateProfile(ctx context.Context, partnerID uuid.UUID, req ProfileReq) httpx.ServiceResult[PartnerView] {
	if f := validatePartnerText(req.Name, req.WorkDescription, req.LegalName, req.Phone, req.Address, true); f != nil {
		return failFields[PartnerView](CodeValidation, f)
	}
	p, err := s.repo.UpdateProfile(ctx, partnerID, ProfileFields{
		Name:      strings.TrimSpace(req.Name),
		Work:      strings.TrimSpace(req.WorkDescription),
		LegalName: strings.TrimSpace(req.LegalName),
		Phone:     strings.TrimSpace(req.Phone),
		Address:   strings.TrimSpace(req.Address),
	})
	if err != nil {
		return persist[PartnerView]("update profile", err)
	}
	return httpx.Ok(partnerToView(p), CodeProfileSaved)
}

func (s *service) CloseAccount(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[struct{}] {
	if err := s.repo.Close(ctx, partnerID); err != nil {
		return persist[struct{}]("close partner", err)
	}
	return httpx.Ok(struct{}{}, CodeClosed)
}

// Attribute ties a freshly-signed-up business to the partner behind a referral code (signup-link only).
// A no-op for an unknown/empty code. Called by the business sign-up path at the composition root. The
// underlying UPDATE only sets attribution when it is still NULL, so it can never be overwritten.
func (s *service) Attribute(ctx context.Context, businessID uuid.UUID, code string) error {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil
	}
	row, err := s.repo.referralCode(ctx, code)
	if err != nil || !row.ok {
		return err // unknown code → no attribution (err only on a real DB failure)
	}
	return s.repo.attribute(ctx, businessID, row.partnerID)
}

// --- admin: accrual policy ---

func (s *service) GetConfig(ctx context.Context) httpx.ServiceResult[AccrualConfigView] {
	rate, win, err := s.repo.AccrualConfig(ctx)
	if err != nil {
		return persist[AccrualConfigView]("accrual config", err)
	}
	return httpx.Ok(AccrualConfigView{RateBps: rate, WindowMonths: win}, CodeConfig)
}

func (s *service) SetConfig(ctx context.Context, req AccrualConfigReq) httpx.ServiceResult[AccrualConfigView] {
	if req.RateBps < 0 || req.RateBps > 10000 || req.WindowMonths < 0 || req.WindowMonths > 120 {
		return fail[AccrualConfigView](CodeValidation)
	}
	rate, win, err := s.repo.SetAccrualConfig(ctx, req.RateBps, req.WindowMonths)
	if err != nil {
		return persist[AccrualConfigView]("set accrual config", err)
	}
	return httpx.Ok(AccrualConfigView{RateBps: rate, WindowMonths: win}, CodeConfig)
}

// --- helpers ---

func (s *service) referralLink(code string) string {
	if code == "" {
		return ""
	}
	return s.linkBase + "/r/" + code
}

func startOfMonth(t time.Time) time.Time {
	y, m, _ := t.Date()
	return time.Date(y, m, 1, 0, 0, 0, 0, t.Location())
}

const referralAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no ambiguous 0/O/1/I

func newReferralCode() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	out := make([]byte, 8)
	for i, c := range b {
		out[i] = referralAlphabet[int(c)%len(referralAlphabet)]
	}
	return string(out)
}

// compile-time guard the repo row type stays referenced.
var _ = db.Partner{}

// validatePartnerText bounds the free-text partner fields (QA PT-05..12): a name is required and fits a
// card, descriptions/addresses are capped, a phone looks like a phone.
func validatePartnerText(name, work, legal, phone, address string, nameRequired bool) map[string]string {
	f := map[string]string{}
	n := strings.TrimSpace(name)
	if nameRequired && n == "" {
		f["name"] = "required"
	}
	if utf8.RuneCountInString(n) > 100 {
		f["name"] = "must be at most 100 characters"
	}
	if utf8.RuneCountInString(strings.TrimSpace(work)) > 1000 {
		f["workDescription"] = "must be at most 1000 characters"
	}
	if utf8.RuneCountInString(strings.TrimSpace(legal)) > 150 {
		f["legalName"] = "must be at most 150 characters"
	}
	if utf8.RuneCountInString(strings.TrimSpace(address)) > 300 {
		f["address"] = "must be at most 300 characters"
	}
	if ph := strings.TrimSpace(phone); ph != "" {
		digits, ok := 0, true
		for i, r := range ph {
			switch {
			case r >= '0' && r <= '9':
				digits++
			case r == '+' && i == 0, r == ' ', r == '-', r == '(', r == ')', r == '.':
			default:
				ok = false
			}
		}
		if !ok || digits < 7 || digits > 15 {
			f["phone"] = "must be a valid phone number"
		}
	}
	if len(f) == 0 {
		return nil
	}
	return f
}

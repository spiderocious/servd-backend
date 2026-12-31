package payout

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/otpdelivery"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

// Adding a payout account is a two-step, OTP-confirmed flow (replaces manager approval, RFC §6h.ii):
//
//	step 1  POST /owner/payout-accounts          re-validate bank+number with the active provider,
//	                                             reject duplicates, park the resolved account in Redis,
//	                                             email the owner a code → { challengeId }
//	step 2  POST /owner/payout-accounts/confirm  verify the code → save the account (verified=true).
//	                                             A wrong code saves nothing.
//
// The pending account lives only in Redis (10-minute TTL, same as the code); nothing is written to
// Postgres until the code is confirmed. The code itself is issued through the shared OTP store under
// a payout-specific id, so it can never collide with (or reset the cooldown of) the owner's sign-in code.

const (
	pendingTTL    = 10 * time.Minute
	otpIDPrefix   = "payout-acct:"
	pendingPrefix = "payout:acct:pending:"
)

var nubanRE = regexp.MustCompile(`^\d{10}$`)

// OTPStore is the slice of auth.OTPStore the flow needs.
type OTPStore interface {
	Issue(ctx context.Context, id string) (string, error)
	Verify(ctx context.Context, id, code string) error
}

// OTPQueue schedules asynchronous code delivery (outbox → worker).
type OTPQueue interface {
	Enqueue(ctx context.Context, id, to string, purpose otpdelivery.Purpose) error
}

// PendingAccount is a name-resolved account awaiting its confirmation code.
type PendingAccount struct {
	BusinessID            string `json:"businessId"`
	UserID                string `json:"userId"`
	BankCode              string `json:"bankCode"`
	Number                string `json:"number"`
	AccountName           string `json:"accountName"`
	ProviderDestinationID string `json:"providerDestinationId"` // Bachs pd_...; empty for Payshiga/Paystack (sprint 016)
	MakeDefault           bool   `json:"makeDefault"`
	Email                 string `json:"email"`
}

// PendingStore parks a PendingAccount between step 1 and step 2.
type PendingStore interface {
	Put(ctx context.Context, challengeID string, p PendingAccount) error
	Get(ctx context.Context, challengeID string) (PendingAccount, bool, error)
	Delete(ctx context.Context, challengeID string) error
}

// RedisPending is the production PendingStore.
type RedisPending struct{ Redis *goredis.Client }

func (r RedisPending) Put(ctx context.Context, id string, p PendingAccount) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return r.Redis.Set(ctx, pendingPrefix+id, raw, pendingTTL).Err()
}

func (r RedisPending) Get(ctx context.Context, id string) (PendingAccount, bool, error) {
	raw, err := r.Redis.Get(ctx, pendingPrefix+id).Bytes()
	if errors.Is(err, goredis.Nil) {
		return PendingAccount{}, false, nil
	}
	if err != nil {
		return PendingAccount{}, false, err
	}
	var p PendingAccount
	if err := json.Unmarshal(raw, &p); err != nil {
		return PendingAccount{}, false, nil // corrupt ⇒ treat as gone
	}
	return p, true, nil
}

func (r RedisPending) Delete(ctx context.Context, id string) error {
	return r.Redis.Del(ctx, pendingPrefix+id).Err()
}

// AddFlow bundles the collaborators of the two-step add. Unset ⇒ adding an account is unavailable.
type AddFlow struct {
	OTP     OTPStore
	Queue   OTPQueue
	Pending PendingStore
}

// WithAddFlow enables the add-account flow on the service.
func (s *service) WithAddFlow(f AddFlow) *service {
	s.flow = &f
	return s
}

// ---- shared validation ----

// validateAccountInput trims + checks the bank/number shape and that the bank is one the active
// provider lists. Returns the cleaned values or a failure.
func (s *service) validateAccountInput(ctx context.Context, bankCode, number string) (string, string, *httpx.Failure) {
	bank := strings.TrimSpace(bankCode)
	acct := strings.TrimSpace(number)
	fields := map[string]string{}
	if bank == "" {
		fields["bankCode"] = "required"
	}
	if acct == "" {
		fields["accountNumber"] = "required"
	} else if !nubanRE.MatchString(acct) {
		fields["accountNumber"] = "must be a 10-digit account number"
	}
	if len(fields) > 0 {
		f := httpx.NewFailure(CodeValidation).WithFields(fields)
		return "", "", &f
	}
	if !s.bankKnown(ctx, bank) {
		f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{"bankCode": "unknown bank"})
		return "", "", &f
	}
	return bank, acct, nil
}

func (s *service) bankKnown(ctx context.Context, code string) bool {
	for _, b := range s.banks.List(ctx) {
		if b.Code == code {
			return true
		}
	}
	return false
}

// resolveName runs a lightweight name-enquiry for the live typeahead (the Resolve endpoint). It never
// creates a provider-side object — for Bachs this is NUBAN-shape validation only (the real name lands
// at EnsureDestination time); for Payshiga/Paystack it's their real name-enquiry. resolved=false (no
// failure) means "no such account"; a failure means the provider couldn't be reached.
func (s *service) resolveName(ctx context.Context, bank, acct string) (string, bool, *httpx.Failure) {
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("select provider: " + err.Error())
		return "", false, &f
	}
	name, err := prov.ResolveAccount(ctx, providers.AccountQuery{BankCode: bank, AccountNumber: acct})
	if err != nil {
		f := httpx.NewFailure(CodeProviderDown)
		return "", false, &f
	}
	return name.AccountName, name.Resolved, nil
}

// ensureDestination runs the provider's one-call destination lifecycle (sprint 016): it resolves the
// account holder name AND registers the payout destination (where the provider has one). usable=false
// (no failure) means the provider answered "can't use this account"; a failure means the provider
// itself couldn't be reached. destID is the provider-side destination id ("" for Payshiga/Paystack).
func (s *service) ensureDestination(ctx context.Context, bank, acct string) (name, destID string, usable bool, f *httpx.Failure) {
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		ff := httpx.NewFailure(CodePersist).WithDiagnostic("select provider: " + err.Error())
		return "", "", false, &ff
	}
	dest, err := prov.EnsureDestination(ctx, providers.DestinationQuery{BankCode: bank, AccountNumber: acct, Currency: "NGN"})
	if err != nil {
		ff := httpx.NewFailure(CodeProviderDown)
		return "", "", false, &ff
	}
	// A provider that resolves a name but reports it un-usable, or returns an empty name, is treated as
	// "couldn't confirm this account" — the OTP screen must never show a blank/unresolved holder.
	return dest.AccountName, dest.ProviderDestinationID, dest.Usable && dest.AccountName != "", nil
}

// isDuplicate reports whether the business already has this bank+number.
func (s *service) isDuplicate(ctx context.Context, businessID uuid.UUID, bank, acct string) (bool, error) {
	rows, err := s.repo.ListAccounts(ctx, businessID)
	if err != nil {
		return false, err
	}
	for _, a := range rows {
		if a.BankCode == bank && a.AccountNumber == acct {
			return true, nil
		}
	}
	return false, nil
}

// ---- step 1 ----

func (s *service) StartAddAccount(ctx context.Context, businessID, userID uuid.UUID, req AddAccountReq) httpx.ServiceResult[AddAccountChallengeView] {
	if s.flow == nil {
		return httpx.Err[AddAccountChallengeView](httpx.NewFailure(CodePersist).WithDiagnostic("add-account flow not configured"))
	}
	bank, acct, f := s.validateAccountInput(ctx, req.BankCode, req.AccountNumber)
	if f != nil {
		return httpx.Err[AddAccountChallengeView](*f)
	}
	dup, err := s.isDuplicate(ctx, businessID, bank, acct)
	if err != nil {
		return persist[AddAccountChallengeView]("list accounts", err)
	}
	if dup {
		return fail[AddAccountChallengeView](CodeAccountDuplicate)
	}
	// Re-validate server-side with the active provider — the client's earlier live lookup is a
	// convenience only, never trusted. For a destination-object provider (Bachs) this ALSO registers the
	// payout destination and returns its id, in the same call (sprint 016).
	name, destID, usable, f := s.ensureDestination(ctx, bank, acct)
	if f != nil {
		return httpx.Err[AddAccountChallengeView](*f)
	}
	if !usable {
		return fail[AddAccountChallengeView](CodeNameMismatch)
	}
	email, ok, err := s.repo.OwnerEmail(ctx, businessID, userID)
	if err != nil {
		return persist[AddAccountChallengeView]("owner email", err)
	}
	if !ok {
		return httpx.Err[AddAccountChallengeView](httpx.NewFailure(CodePersist).WithDiagnostic("signed-in user has no email"))
	}

	challengeID, err := newChallengeID()
	if err != nil {
		return persist[AddAccountChallengeView]("challenge id", err)
	}
	pending := PendingAccount{
		BusinessID: businessID.String(), UserID: userID.String(), BankCode: bank, Number: acct,
		AccountName: name, ProviderDestinationID: destID, MakeDefault: req.MakeDefault, Email: email,
	}
	if err := s.flow.Pending.Put(ctx, challengeID, pending); err != nil {
		return persist[AddAccountChallengeView]("park pending account", err)
	}
	if f := s.issueAndSend(ctx, challengeID, email); f != nil {
		_ = s.flow.Pending.Delete(ctx, challengeID)
		return httpx.Err[AddAccountChallengeView](*f)
	}
	return httpx.Ok(challengeView(challengeID, pending), CodeAccountOTPSent)
}

// issueAndSend issues the code under the payout-specific id and enqueues its delivery.
func (s *service) issueAndSend(ctx context.Context, challengeID, email string) *httpx.Failure {
	otpID := otpIDPrefix + challengeID
	if _, err := s.flow.OTP.Issue(ctx, otpID); err != nil {
		if errors.Is(err, auth.ErrResendTooSoon) {
			f := httpx.NewFailure(CodeAccountOTPResend)
			return &f
		}
		f := httpx.NewFailure(CodePersist).WithDiagnostic("otp issue: " + err.Error())
		return &f
	}
	if err := s.flow.Queue.Enqueue(ctx, otpID, email, otpdelivery.PurposePayoutAccount); err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("enqueue otp: " + err.Error())
		return &f
	}
	return nil
}

// ---- resend ----

func (s *service) ResendAddAccountOTP(ctx context.Context, businessID, userID uuid.UUID, req ResendAccountReq) httpx.ServiceResult[AddAccountChallengeView] {
	if s.flow == nil {
		return httpx.Err[AddAccountChallengeView](httpx.NewFailure(CodePersist).WithDiagnostic("add-account flow not configured"))
	}
	pending, found, f := s.loadPending(ctx, businessID, userID, req.ChallengeID)
	if f != nil {
		return httpx.Err[AddAccountChallengeView](*f)
	}
	if !found {
		return fail[AddAccountChallengeView](CodeAccountChallengeGone)
	}
	if f := s.issueAndSend(ctx, strings.TrimSpace(req.ChallengeID), pending.Email); f != nil {
		return httpx.Err[AddAccountChallengeView](*f)
	}
	return httpx.Ok(challengeView(strings.TrimSpace(req.ChallengeID), pending), CodeAccountOTPSent)
}

// ---- step 2 ----

func (s *service) ConfirmAddAccount(ctx context.Context, businessID, userID uuid.UUID, req ConfirmAccountReq) httpx.ServiceResult[AccountView] {
	if s.flow == nil {
		return httpx.Err[AccountView](httpx.NewFailure(CodePersist).WithDiagnostic("add-account flow not configured"))
	}
	code := strings.TrimSpace(req.Code)
	if code == "" {
		return failFields[AccountView](CodeValidation, map[string]string{"code": "required"})
	}
	challengeID := strings.TrimSpace(req.ChallengeID)
	pending, found, f := s.loadPending(ctx, businessID, userID, challengeID)
	if f != nil {
		return httpx.Err[AccountView](*f)
	}
	if !found {
		return fail[AccountView](CodeAccountChallengeGone)
	}

	switch err := s.flow.OTP.Verify(ctx, otpIDPrefix+challengeID, code); {
	case err == nil:
	case errors.Is(err, auth.ErrWrongCode):
		return fail[AccountView](CodeAccountOTPWrong)
	case errors.Is(err, auth.ErrTooManyTries):
		_ = s.flow.Pending.Delete(ctx, challengeID)
		return fail[AccountView](CodeAccountOTPTooMany)
	case errors.Is(err, auth.ErrNoChallenge):
		_ = s.flow.Pending.Delete(ctx, challengeID)
		return fail[AccountView](CodeAccountChallengeGone)
	default:
		return persist[AccountView]("otp verify", err)
	}

	// Code was right. Re-check for a duplicate (a second tab may have won) before writing.
	dup, err := s.isDuplicate(ctx, businessID, pending.BankCode, pending.Number)
	if err != nil {
		return persist[AccountView]("list accounts", err)
	}
	if dup {
		_ = s.flow.Pending.Delete(ctx, challengeID)
		return fail[AccountView](CodeAccountDuplicate)
	}
	// Capture the previous default BEFORE clearing it, so the 16 "payout account changed" email can show
	// the owner what it changed from (the security value of this email).
	prevLabel := ""
	if pending.MakeDefault {
		if accts, lerr := s.repo.ListAccounts(ctx, businessID); lerr == nil {
			for _, a := range accts {
				if a.IsDefault {
					prevLabel = a.BankCode + " " + maskAccount(a.AccountNumber)
					break
				}
			}
		}
		if err := s.repo.ClearDefaults(ctx, businessID); err != nil {
			return persist[AccountView]("clear defaults", err)
		}
	}
	created, err := s.repo.CreateAccount(ctx, db.CreatePayoutAccountParams{
		BusinessID: businessID, BankCode: pending.BankCode, AccountNumber: pending.Number,
		AccountName: pending.AccountName, Verified: true, IsDefault: pending.MakeDefault,
		UsableFrom:            time.Now().Add(s.cooldown),
		ProviderDestinationID: optStr(pending.ProviderDestinationID), // NULL for Payshiga/Paystack (sprint 016)
	})
	if err != nil {
		return persist[AccountView]("create account", err)
	}
	_ = s.flow.Pending.Delete(ctx, challengeID)
	// 16 payout-account-changed security email (best-effort): only when this becomes the default.
	if pending.MakeDefault && s.accountChanged != nil {
		s.accountChanged(ctx, businessID, map[string]any{
			"businessId":      businessID.String(),
			"previousAccount": prevLabel,
			"newAccount":      pending.BankCode + " " + maskAccount(pending.Number),
			"accountName":     pending.AccountName,
			"changedAt":       s.now().Format("2 Jan, 3:04pm"),
		})
	}
	return httpx.Ok(toAccountView(created), CodeAccountAdded)
}

// loadPending fetches a pending account and makes sure it belongs to THIS business + user, so one
// owner can never confirm (or resend) another's challenge by guessing its id.
func (s *service) loadPending(ctx context.Context, businessID, userID uuid.UUID, challengeID string) (PendingAccount, bool, *httpx.Failure) {
	id := strings.TrimSpace(challengeID)
	if id == "" {
		f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{"challengeId": "required"})
		return PendingAccount{}, false, &f
	}
	p, ok, err := s.flow.Pending.Get(ctx, id)
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("load pending account: " + err.Error())
		return PendingAccount{}, false, &f
	}
	if !ok || p.BusinessID != businessID.String() || p.UserID != userID.String() {
		return PendingAccount{}, false, nil
	}
	return p, true, nil
}

func challengeView(id string, p PendingAccount) AddAccountChallengeView {
	return AddAccountChallengeView{
		ChallengeID: id, Email: maskEmail(p.Email), AccountName: p.AccountName,
		ExpiresIn: int(pendingTTL.Seconds()),
	}
}

// optStr maps "" → nil for a nullable text column (sprint 016: provider_destination_id is NULL for the
// raw-detail providers).
func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func newChallengeID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// maskEmail keeps the first character and the domain: "f***@gmail.com".
func maskEmail(e string) string {
	at := strings.LastIndex(e, "@")
	if at <= 0 {
		return "***"
	}
	return e[:1] + "***" + e[at:]
}

package partner

import (
	"context"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// payoutService is the partner-payout logic: payout accounts, the 4-digit PIN, the balance, and the
// request→hold→transfer→complete/reverse money flow — the SAME rails the business payout uses (wallet
// ledger + the global payment provider), scoped to a partner wallet.
type payoutService struct {
	repo     PayoutRepository
	provider PayoutProviderResolver
	balances PayoutBalances
	cur      money.Currency
	now      func() time.Time
}

func NewPayoutService(repo PayoutRepository, provider PayoutProviderResolver, balances PayoutBalances) *payoutService {
	return &payoutService{repo: repo, provider: provider, balances: balances, cur: money.NGN, now: time.Now}
}

func pfail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func ppersist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

func isFourDigits(s string) bool {
	if len(s) != 4 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// --- accounts ---

func (s *payoutService) ListAccounts(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[[]AccountView] {
	rows, err := s.repo.ListAccounts(ctx, partnerID)
	if err != nil {
		return ppersist[[]AccountView]("list accounts", err)
	}
	out := make([]AccountView, 0, len(rows))
	for _, a := range rows {
		out = append(out, accountToView(a))
	}
	return httpx.Ok(out, CodePayoutAccounts)
}

// ResolveAccount runs name-enquiry (shown before the partner saves an account).
func (s *payoutService) ResolveAccount(ctx context.Context, req ResolveAccountReq) httpx.ServiceResult[ResolvedAccountView] {
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return ppersist[ResolvedAccountView]("provider", err)
	}
	name, err := prov.ResolveAccount(ctx, providers.AccountQuery{BankCode: req.BankCode, AccountNumber: req.AccountNumber})
	if err != nil || !name.Resolved {
		return pfail[ResolvedAccountView](CodePayoutResolveFailed)
	}
	return httpx.Ok(ResolvedAccountView{AccountName: name.AccountName}, CodePayoutResolved)
}

// AddAccount resolves + registers the destination and stores the account (first account becomes default).
func (s *payoutService) AddAccount(ctx context.Context, partnerID uuid.UUID, req AddAccountReq) httpx.ServiceResult[AccountView] {
	bank := strings.TrimSpace(req.BankCode)
	num := strings.TrimSpace(req.AccountNumber)
	if bank == "" || num == "" {
		return pfail[AccountView](CodePayoutValidation)
	}
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return ppersist[AccountView]("provider", err)
	}
	dest, err := prov.EnsureDestination(ctx, providers.DestinationQuery{BankCode: bank, AccountNumber: num, Currency: string(s.cur)})
	if err != nil || dest.AccountName == "" {
		return pfail[AccountView](CodePayoutResolveFailed)
	}
	existing, err := s.repo.ListAccounts(ctx, partnerID)
	if err != nil {
		return ppersist[AccountView]("list accounts", err)
	}
	isDefault := len(existing) == 0
	a, err := s.repo.CreateAccount(ctx, partnerID, bank, num, dest.AccountName, true, isDefault)
	if err != nil {
		return ppersist[AccountView]("create account", err)
	}
	if isDefault {
		_ = s.repo.TouchCooldown(ctx, partnerID)
	}
	return httpx.Ok(accountToView(a), CodePayoutAccountAdded)
}

func (s *payoutService) SetDefaultAccount(ctx context.Context, partnerID, accountID uuid.UUID) httpx.ServiceResult[struct{}] {
	if _, found, err := s.repo.GetAccount(ctx, partnerID, accountID); err != nil {
		return ppersist[struct{}]("get account", err)
	} else if !found {
		return pfail[struct{}](CodePayoutAccountNotFound)
	}
	if err := s.repo.SetDefaultAccount(ctx, partnerID, accountID); err != nil {
		return ppersist[struct{}]("set default", err)
	}
	return httpx.Ok(struct{}{}, CodePayoutDefaultSet)
}

// --- PIN ---

func (s *payoutService) PinStatus(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[PinView] {
	_, set, err := s.repo.GetPin(ctx, partnerID)
	if err != nil {
		return ppersist[PinView]("pin status", err)
	}
	view := PinView{HasPin: set}
	if set {
		if changed, ok, cerr := s.repo.PinChangedAt(ctx, partnerID); cerr == nil && ok {
			c := changed
			view.ChangedAt = &c
		}
	}
	return httpx.Ok(view, CodePayoutPinStatus)
}

func (s *payoutService) SetPin(ctx context.Context, partnerID uuid.UUID, req SetPinReq) httpx.ServiceResult[PinView] {
	if !isFourDigits(req.NewPin) {
		return pfail[PinView](CodePayoutPinInvalid)
	}
	hash, err := auth.HashSecret(req.NewPin)
	if err != nil {
		return ppersist[PinView]("hash pin", err)
	}
	if err := s.repo.UpsertPin(ctx, partnerID, hash); err != nil {
		return ppersist[PinView]("save pin", err)
	}
	return httpx.Ok(PinView{HasPin: true}, CodePayoutPinSaved)
}

func (s *payoutService) verifyPin(ctx context.Context, partnerID uuid.UUID, pin string) (bool, error) {
	hash, set, err := s.repo.GetPin(ctx, partnerID)
	if err != nil || !set {
		return false, err
	}
	return auth.VerifySecret(pin, hash), nil
}

// --- balance + payouts ---

func (s *payoutService) Balance(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[PayoutBalanceView] {
	bal, err := s.balances.OwnerAvailable(ctx, partnerID, s.cur)
	if err != nil {
		return ppersist[PayoutBalanceView]("balance", err)
	}
	return httpx.Ok(PayoutBalanceView{Available: bal}, CodePayoutBalance)
}

func (s *payoutService) ListPayouts(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[[]PayoutView] {
	rows, err := s.repo.ListPayouts(ctx, partnerID, 100)
	if err != nil {
		return ppersist[[]PayoutView]("list payouts", err)
	}
	out := make([]PayoutView, 0, len(rows))
	for _, p := range rows {
		out = append(out, payoutRowToView(p, s.cur))
	}
	return httpx.Ok(out, CodePayoutList)
}

// Request is the request→PIN→hold→transfer flow: verify PIN, check available ≥ amount, HOLD the money
// in the wallet (debit partner available → credit platform payout-clearing) inside a tx with the payout
// row, then call the provider Transfer. On failure the hold is reversed.
func (s *payoutService) Request(ctx context.Context, partnerID uuid.UUID, req RequestPayoutReq) httpx.ServiceResult[PayoutView] {
	if req.AmountMinor <= 0 {
		return pfail[PayoutView](CodePayoutValidation)
	}
	// PIN gate.
	ok, err := s.verifyPin(ctx, partnerID, strings.TrimSpace(req.Pin))
	if err != nil {
		return ppersist[PayoutView]("verify pin", err)
	}
	if !ok {
		return pfail[PayoutView](CodePayoutPinWrong)
	}
	// Resolve the destination account (explicit or default).
	var acct db.PartnerPayoutAccount
	var found bool
	if strings.TrimSpace(req.AccountID) != "" {
		id, perr := uuid.Parse(req.AccountID)
		if perr != nil {
			return pfail[PayoutView](CodePayoutValidation)
		}
		acct, found, err = s.repo.GetAccount(ctx, partnerID, id)
	} else {
		acct, found, err = s.repo.DefaultAccount(ctx, partnerID)
	}
	if err != nil {
		return ppersist[PayoutView]("get account", err)
	}
	if !found {
		return pfail[PayoutView](CodePayoutAccountNotFound)
	}
	// Balance check.
	amt := money.New(req.AmountMinor, s.cur)
	bal, err := s.balances.OwnerAvailable(ctx, partnerID, s.cur)
	if err != nil {
		return ppersist[PayoutView]("balance", err)
	}
	if bal.Amount() < amt.Amount() {
		return pfail[PayoutView](CodePayoutInsufficient)
	}

	// HOLD + payout row, one tx.
	idemKey := "partner-payout:" + uuid.NewString()
	accountID := acct.ID
	var payout db.PartnerPayout
	err = s.repo.Tx(ctx, func(tx pgx.Tx) error {
		if _, perr := wallet.NewEngine().Post(ctx, tx, wallet.Spec{
			Kind:           wallet.JKindPayout,
			IdempotencyKey: idemKey,
			Memo:           "partner payout hold",
			Lines: []wallet.Entry{
				wallet.Debit(wallet.Partner(partnerID), wallet.KindAvailable, amt),
				wallet.Credit(wallet.Platform(), wallet.KindPayoutClearing, amt),
			},
		}); perr != nil {
			return perr
		}
		p, perr := s.repo.CreatePayout(ctx, partnerID, &accountID, amt.Amount(), string(s.cur), idemKey)
		if perr != nil {
			return perr
		}
		payout = p
		return nil
	})
	if err != nil {
		return ppersist[PayoutView]("hold payout", err)
	}

	// Provider transfer (network call, outside the tx).
	prov, perr := s.provider.Payment(ctx)
	if perr != nil {
		return ppersist[PayoutView]("provider", perr)
	}
	res, terr := prov.Transfer(ctx, providers.TransferReq{
		Reference: idemKey, Amount: amt, BankCode: acct.BankCode, AccountNumber: acct.AccountNumber,
		AccountName: acct.AccountName, Narration: "Servd partner payout",
	})
	if terr != nil || res.Status == "failed" {
		_ = s.reverse(ctx, partnerID, payout.ID, amt, idemKey)
		return pfail[PayoutView](CodePayoutTransferFailed)
	}
	if res.ProviderRef != "" {
		_ = s.repo.SetProviderRef(ctx, payout.ID, res.ProviderRef)
	}
	if res.Status == "completed" {
		_ = s.repo.MarkCompleted(ctx, payout.ID, res.ProviderRef)
		payout.Status = "completed"
	}
	return httpx.Ok(payoutToView(payout, s.cur), CodePayoutRequested)
}

// reverse puts the held money back into the partner's available wallet and marks the payout failed.
func (s *payoutService) reverse(ctx context.Context, partnerID, payoutID uuid.UUID, amt money.Money, idemKey string) error {
	return s.repo.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := wallet.NewEngine().Post(ctx, tx, wallet.Spec{
			Kind:           wallet.JKindReversal,
			IdempotencyKey: "partner-payout-rev:" + idemKey,
			Memo:           "partner payout reversal",
			Lines: []wallet.Entry{
				wallet.Credit(wallet.Partner(partnerID), wallet.KindAvailable, amt),
				wallet.Debit(wallet.Platform(), wallet.KindPayoutClearing, amt),
			},
		}); err != nil {
			return err
		}
		return s.repo.MarkFailed(ctx, payoutID)
	})
}

// --- auto-payout (schedule + minimum) ---

// AutoPayoutRow is the stored auto-payout config, passed between the service and repo.
type AutoPayoutRow struct {
	Enabled       bool
	Frequency     string
	MinMinor      int64
	AlertsEnabled bool
}

// AutoPayoutView is the current auto-payout config (Settings → Payouts). `alertsEnabled` is the
// "Payout alerts" toggle.
type AutoPayoutView struct {
	Enabled       bool        `json:"enabled"`
	Frequency     string      `json:"frequency"` // "daily" | "weekly" | "monthly"
	MinAmount     money.Money `json:"minAmount"`
	AlertsEnabled bool        `json:"alertsEnabled"`
}

type SetAutoPayoutReq struct {
	Enabled        bool   `json:"enabled"`
	Frequency      string `json:"frequency"`
	MinAmountMinor int64  `json:"minAmountMinor"`
	AlertsEnabled  bool   `json:"alertsEnabled"`
}

func (s *payoutService) GetAutoPayout(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[AutoPayoutView] {
	cfg, _, err := s.repo.GetAutoPayout(ctx, partnerID)
	if err != nil {
		return ppersist[AutoPayoutView]("auto-payout", err)
	}
	if cfg.Frequency == "" {
		cfg.Frequency = "monthly"
	}
	return httpx.Ok(AutoPayoutView{
		Enabled: cfg.Enabled, Frequency: cfg.Frequency, MinAmount: money.New(cfg.MinMinor, s.cur), AlertsEnabled: cfg.AlertsEnabled,
	}, CodePayoutAutoGet)
}

func (s *payoutService) SetAutoPayout(ctx context.Context, partnerID uuid.UUID, req SetAutoPayoutReq) httpx.ServiceResult[AutoPayoutView] {
	freq := req.Frequency
	switch freq {
	case "daily", "weekly", "monthly":
	default:
		freq = "monthly"
	}
	if req.MinAmountMinor < 0 {
		return pfail[AutoPayoutView](CodePayoutValidation)
	}
	cfg := AutoPayoutRow{Enabled: req.Enabled, Frequency: freq, MinMinor: req.MinAmountMinor, AlertsEnabled: req.AlertsEnabled}
	if err := s.repo.UpsertAutoPayout(ctx, partnerID, cfg); err != nil {
		return ppersist[AutoPayoutView]("set auto-payout", err)
	}
	return httpx.Ok(AutoPayoutView{
		Enabled: req.Enabled, Frequency: freq, MinAmount: money.New(req.MinAmountMinor, s.cur), AlertsEnabled: req.AlertsEnabled,
	}, CodePayoutAutoSet)
}

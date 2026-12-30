package payout

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/ledger"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// Sentinel errors for the admin re-queue seam (RequeuePayout returns a plain error, not a
// ServiceResult, since its caller is the admin module rather than an HTTP controller).
var (
	errPayoutNotFound     = errors.New("payout: not found")
	errPayoutNotRequeable = errors.New("payout: not in a re-queable (failed) state")
)

type service struct {
	repo     Repository
	provider Provider
	balances Balances
	banks    Banks
	log      *slog.Logger
	flow     *AddFlow // two-step OTP-confirmed add-account flow; nil ⇒ unavailable
	// cooldown is how long a newly added account must wait before it can receive a payout (C-08). 0 ⇒ none.
	cooldown time.Duration
}

// WithAccountCooldown sets the new-account cooldown (default none; the composition root passes 24h).
func (s *service) WithAccountCooldown(d time.Duration) *service {
	s.cooldown = d
	return s
}

func NewService(repo Repository, provider Provider, balances Balances, banks Banks, log *slog.Logger) *service {
	return &service{repo: repo, provider: provider, balances: balances, banks: banks, log: log}
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// ============================ accounts ============================

func (s *service) ListAccounts(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]AccountView] {
	rows, err := s.repo.ListAccounts(ctx, businessID)
	if err != nil {
		return persist[[]AccountView]("list accounts", err)
	}
	out := make([]AccountView, 0, len(rows))
	for _, a := range rows {
		out = append(out, toAccountView(a))
	}
	return httpx.Ok(out, CodeAccountList)
}

func (s *service) SetDefaultAccount(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[AccountView] {
	if _, found, err := s.repo.GetAccount(ctx, businessID, id); err != nil {
		return persist[AccountView]("get account", err)
	} else if !found {
		return fail[AccountView](CodeAccountNotFound)
	}
	if err := s.repo.ClearDefaults(ctx, businessID); err != nil {
		return persist[AccountView]("clear defaults", err)
	}
	a, err := s.repo.SetDefault(ctx, businessID, id)
	if err != nil {
		return persist[AccountView]("set default", err)
	}
	return httpx.Ok(toAccountView(a), CodeAccountDefault)
}

// Resolve is a live name-enquiry (RFC §6h) the owner sees as they type an account number. The bank
// must be one the ACTIVE provider lists, and the number a 10-digit NUBAN, before we spend a lookup.
func (s *service) Resolve(ctx context.Context, req ResolveReq) httpx.ServiceResult[NameView] {
	bank, acct, f := s.validateAccountInput(ctx, req.BankCode, req.AccountNumber)
	if f != nil {
		return httpx.Err[NameView](*f)
	}
	name, resolved, f := s.resolveName(ctx, bank, acct)
	if f != nil {
		return httpx.Err[NameView](*f)
	}
	return httpx.Ok(NameView{AccountName: name, Resolved: resolved}, CodeNameResolved)
}

func (s *service) Banks(ctx context.Context) httpx.ServiceResult[[]BankView] {
	list := s.banks.List(ctx)
	out := make([]BankView, 0, len(list))
	for _, b := range list {
		out = append(out, BankView{Code: b.Code, Name: b.Name})
	}
	return httpx.Ok(out, CodeBankList)
}

func (s *service) Balance(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BalanceView] {
	avail, err := s.balances.Available(ctx, businessID, money.NGN)
	if err != nil {
		return persist[BalanceView]("read balance", err)
	}
	return httpx.Ok(BalanceView{Available: avail}, CodeBalance)
}

// ============================ request / approve / reject ============================

// Request records a payout awaiting manager approval (RFC §6h). It checks the available balance up
// front, but the authoritative hold happens at execution (the ledger post is inside the exec tx).
// checkPin enforces the payout PIN: nothing to check when the business has none; otherwise the PIN must be
// supplied and correct. Returns the failure to surface, or nil to proceed.
func (s *service) checkPin(ctx context.Context, businessID uuid.UUID, pin string) (httpx.Failure, bool) {
	cur, set, err := s.repo.GetPin(ctx, businessID)
	if err != nil {
		return httpx.NewFailure(CodePersist).WithDiagnostic("get pin: " + err.Error()), true
	}
	if !set {
		return httpx.Failure{}, false
	}
	if strings.TrimSpace(pin) == "" {
		return httpx.NewFailure(CodePinRequired), true
	}
	if !auth.VerifySecret(pin, cur.PinHash) {
		return httpx.NewFailure(CodePinWrong), true
	}
	return httpx.Failure{}, false
}

// ApprovePayoutWithPin is ApprovePayout behind the payout PIN gate.
func (s *service) ApprovePayoutWithPin(ctx context.Context, businessID, id, approvedBy uuid.UUID, pin string) httpx.ServiceResult[PayoutView] {
	if f, bad := s.checkPin(ctx, businessID, pin); bad {
		return httpx.Err[PayoutView](f)
	}
	return s.ApprovePayout(ctx, businessID, id, approvedBy)
}

func (s *service) Request(ctx context.Context, businessID uuid.UUID, req RequestReq) httpx.ServiceResult[PayoutView] {
	if f, bad := s.checkPin(ctx, businessID, req.Pin); bad {
		return httpx.Err[PayoutView](f)
	}
	acctID, err := uuid.Parse(strings.TrimSpace(req.AccountID))
	if err != nil {
		return failFields[PayoutView](CodeValidation, map[string]string{"accountId": "invalid"})
	}
	if req.AmountMinor <= 0 {
		return fail[PayoutView](CodeBadAmount)
	}
	acct, found, err := s.repo.GetAccount(ctx, businessID, acctID)
	if err != nil {
		return persist[PayoutView]("get account", err)
	}
	if !found {
		return fail[PayoutView](CodeAccountNotFound)
	}
	if !acct.Verified {
		return fail[PayoutView](CodeUnverifiedAccount)
	}
	if acct.UsableFrom.After(time.Now()) {
		return fail[PayoutView](CodeAccountCoolingDown)
	}
	avail, err := s.balances.Available(ctx, businessID, money.NGN)
	if err != nil {
		return persist[PayoutView]("read balance", err)
	}
	if req.AmountMinor > avail.Amount() {
		return fail[PayoutView](CodeInsufficientFunds)
	}

	key := "po:" + uuid.NewString()
	created, err := s.repo.CreatePayout(ctx, db.CreatePayoutParams{
		BusinessID: businessID, PayoutAccountID: optUUID(&acctID), AmountMinor: req.AmountMinor,
		Currency: string(money.NGN), Status: StatusRequested, IdempotencyKey: key,
	})
	if err != nil {
		return persist[PayoutView]("create payout", err)
	}
	// announce the request (worker notifies managers); best-effort within its own tx.
	_ = s.repo.Tx(ctx, func(tr TxRepository) error {
		bid := businessID
		return tr.Enqueue(ctx, EventPayoutRequested, &bid, nil, payoutEventPayload{
			PayoutID: created.ID.String(), Status: created.Status, AmountMinor: created.AmountMinor, Currency: created.Currency,
		})
	})
	return httpx.Ok(toPayoutView(created), CodePayoutRequested)
}

// ApprovePayout is the manager gate (RFC §6h). Approval only flips state; the worker executes the
// transfer. Approval is idempotent — a payout not in 'requested' yields not_approvable.
func (s *service) ApprovePayout(ctx context.Context, businessID, id, approvedBy uuid.UUID) httpx.ServiceResult[PayoutView] {
	p, ok, err := s.repo.Approve(ctx, businessID, id, approvedBy)
	if err != nil {
		return persist[PayoutView]("approve", err)
	}
	if !ok {
		// distinguish not-found from wrong-state
		if _, found, gerr := s.repo.GetPayout(ctx, businessID, id); gerr == nil && !found {
			return fail[PayoutView](CodePayoutNotFound)
		}
		return fail[PayoutView](CodeNotApprovable)
	}
	_ = s.repo.Tx(ctx, func(tr TxRepository) error {
		bid := businessID
		return tr.Enqueue(ctx, EventPayoutApproved, &bid, nil, payoutEventPayload{
			PayoutID: p.ID.String(), Status: p.Status, AmountMinor: p.AmountMinor, Currency: p.Currency,
		})
	})
	return httpx.Ok(toPayoutView(p), CodePayoutApproved)
}

// RejectPayout rejects a requested payout (RFC §6h).
func (s *service) RejectPayout(ctx context.Context, businessID, id, approvedBy uuid.UUID, req RejectReq) httpx.ServiceResult[PayoutView] {
	p, ok, err := s.repo.Reject(ctx, businessID, id, approvedBy, strings.TrimSpace(req.Reason))
	if err != nil {
		return persist[PayoutView]("reject", err)
	}
	if !ok {
		if _, found, gerr := s.repo.GetPayout(ctx, businessID, id); gerr == nil && !found {
			return fail[PayoutView](CodePayoutNotFound)
		}
		return fail[PayoutView](CodeNotApprovable)
	}
	_ = s.repo.Tx(ctx, func(tr TxRepository) error {
		bid := businessID
		return tr.Enqueue(ctx, EventPayoutRejected, &bid, nil, payoutEventPayload{
			PayoutID: p.ID.String(), Status: p.Status, AmountMinor: p.AmountMinor, Currency: p.Currency, Reason: req.Reason,
		})
	})
	return httpx.Ok(toPayoutView(p), CodePayoutRejected)
}

// ============================ reads ============================

func (s *service) ListPayouts(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]PayoutView] {
	rows, err := s.repo.ListPayouts(ctx, businessID, 100)
	if err != nil {
		return persist[[]PayoutView]("list payouts", err)
	}
	out := make([]PayoutView, 0, len(rows))
	for _, p := range rows {
		out = append(out, toPayoutView(p))
	}
	return httpx.Ok(out, CodePayoutList)
}

func (s *service) GetPayout(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[PayoutView] {
	p, found, err := s.repo.GetPayout(ctx, businessID, id)
	if err != nil {
		return persist[PayoutView]("get payout", err)
	}
	if !found {
		return fail[PayoutView](CodePayoutNotFound)
	}
	return httpx.Ok(toPayoutView(p), CodePayoutDetail)
}

// ============================ admin: re-queue ============================

// RequeuePayout flips a FAILED payout back to 'approved' (RFC §7d.iii). A failed payout already had
// its ledger hold reversed, so the funds are available again; the worker's RunApproved will re-hold
// and re-transfer. The status guard in the query makes this a no-op on any non-failed payout, so a
// double-call can't double-spend. Enqueues the same approved event so the owner sees it re-queued.
func (s *service) RequeuePayout(ctx context.Context, businessID, id uuid.UUID) error {
	p, ok, err := s.repo.Requeue(ctx, businessID, id)
	if err != nil {
		return err
	}
	if !ok {
		// Business-rule rejections carry their code across this plain-error seam (MO-F1) so the admin
		// caller relays a 4xx (not-found → 404, wrong-state → 409) rather than a blanket 500. A raw
		// repo error above stays uncoded and surfaces as the caller's generic server fault.
		if _, found, gerr := s.repo.GetPayout(ctx, businessID, id); gerr == nil && !found {
			return codes.NewError(CodePayoutNotFound, errPayoutNotFound.Error())
		}
		return codes.NewError(CodeNotApprovable, errPayoutNotRequeable.Error())
	}
	_ = s.repo.Tx(ctx, func(tr TxRepository) error {
		bid := businessID
		return tr.Enqueue(ctx, EventPayoutApproved, &bid, nil, payoutEventPayload{
			PayoutID: p.ID.String(), Status: p.Status, AmountMinor: p.AmountMinor, Currency: p.Currency,
		})
	})
	return nil
}

// ============================ worker: execute ============================

// RunApproved executes every approved payout (RFC §6h). For each: flip to processing + post the
// available→payout ledger move in one tx (the authoritative hold), then call the provider Transfer.
// A provider failure marks the payout failed and reverses the hold. Returns the number executed.
func (s *service) RunApproved(ctx context.Context, batch int32) (int, error) {
	approved, err := s.repo.ListApproved(ctx, batch)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range approved {
		if err := s.executeOne(ctx, p); err != nil {
			logging.FromContext(ctx, s.log).Error("payout execute failed",
				"payout", p.ID.String(), "err", err.Error())
			continue
		}
		n++
	}
	return n, nil
}

func (s *service) executeOne(ctx context.Context, p db.Payout) error {
	amt := money.New(p.AmountMinor, money.Currency(p.Currency))

	// 1) hold: flip to processing + debit available, credit payout — idempotent on the payout key.
	// SOLVENCY (BUG-06): the hold is the authoritative draw, so it must re-check available HERE, not
	// trust the request-time check. Two approved payouts can each individually fit `available` yet
	// together exceed it; without this, both debit and `available` goes negative — real money out.
	// We serialise all holds for one business on a tx-scoped advisory lock, then read available
	// WITHIN the tx (so it reflects any sibling hold that already committed). If this payout no
	// longer fits, we mark it failed in the SAME tx (no ledger post) so it leaves the approved queue
	// and never retries into an overdraw.
	const insufficientReason = "insufficient available balance at execution"
	var proceeded, insufficient bool
	if err := s.repo.Tx(ctx, func(tr TxRepository) error {
		// Lock first: the second concurrent hold for this business blocks here until the first
		// commits, then reads the post-debit balance below.
		if err := tr.LockBusinessLedger(ctx, p.BusinessID); err != nil {
			return err
		}
		avail, err := tr.AvailableInTx(ctx, p.BusinessID, money.Currency(p.Currency))
		if err != nil {
			return err
		}
		if amt.Amount() > avail.Amount() {
			// Not solvent. Flip approved→failed in THIS tx (guarded, no ledger post) and enqueue the
			// failed event atomically. The advisory lock + the status guard make this a no-op if a
			// sibling already moved the payout on, so nothing is clobbered and no hold is posted.
			ok, ferr := tr.FailApprovedInTx(ctx, p.ID, insufficientReason)
			if ferr != nil {
				return ferr
			}
			if !ok {
				return nil // a sibling already handled it
			}
			insufficient = true
			bid := p.BusinessID
			return tr.Enqueue(ctx, EventPayoutFailed, &bid, nil, payoutEventPayload{
				PayoutID: p.ID.String(), Status: StatusFailed, AmountMinor: p.AmountMinor,
				Currency: p.Currency, Reason: insufficientReason,
			})
		}
		moved, ok, err := tr.MarkProcessing(ctx, p.ID, nil)
		if err != nil {
			return err
		}
		if !ok {
			return nil // already past approved (another worker took it) — skip
		}
		proceeded = true
		// The hold draws money out of the restaurant's available funds into the payout account.
		// available is credit-grown, so a DEBIT reduces it; payout is the sink we credit.
		if _, err := ledger.Post(ctx, tr.Tx(), ledger.Spec{
			BusinessID: p.BusinessID, Kind: ledger.KindPayout, IdempotencyKey: "payout:" + p.IdempotencyKey,
			Memo: "payout " + p.ID.String(),
			Lines: []ledger.Entry{
				ledger.Debit(ledger.AccountAvailable, amt),
				ledger.Credit(ledger.AccountPayout, amt),
			},
		}); err != nil {
			return err
		}
		_ = moved
		return nil
	}); err != nil {
		return err
	}
	if insufficient {
		logging.FromContext(ctx, s.log).Warn("payout failed: insufficient available at execution",
			"payout", p.ID.String(), "business", p.BusinessID.String(), "amount_minor", p.AmountMinor)
		return nil
	}
	if !proceeded {
		return nil
	}

	// 2) execute the transfer at the provider (outside the tx — a network call).
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return err
	}
	acct, found, err := s.repo.GetAccount(ctx, p.BusinessID, uuid.UUID(p.PayoutAccountID.Bytes))
	if err != nil {
		return err
	}
	bankCode, accountNumber, accountName := "", "", ""
	if found {
		bankCode, accountNumber, accountName = acct.BankCode, acct.AccountNumber, acct.AccountName
	}
	res, terr := prov.Transfer(ctx, providers.TransferReq{
		Reference: p.IdempotencyKey, Amount: amt, BankCode: bankCode,
		AccountNumber: accountNumber, AccountName: accountName, Narration: "Servd payout",
	})
	if terr != nil || res.Status == "failed" {
		reason := "transfer failed"
		if terr != nil {
			reason = terr.Error()
		} else if res.FailReason != "" {
			reason = res.FailReason
		}
		return s.reverseFailed(ctx, p, amt, reason)
	}

	// record the provider ref now (so verify-before-retry can find it if completion lags).
	if res.ProviderRef != "" {
		_ = s.repo.SetProviderRef(ctx, p.ID, res.ProviderRef)
	}
	if res.Status == "completed" {
		return s.markCompleted(ctx, p, res.ProviderRef, res.ReceiptURL)
	}
	// still processing — the worker's VerifyProcessing pass will finish it.
	return nil
}

// reverseFailed reverses the hold and marks the payout failed, one tx.
func (s *service) reverseFailed(ctx context.Context, p db.Payout, amt money.Money, reason string) error {
	if err := s.repo.Tx(ctx, func(tr TxRepository) error {
		// reverse the hold: put the money back into available (credit it) and drain the payout sink
		// (debit it) — the exact mirror of the hold, under a distinct idempotency key.
		if _, err := ledger.Post(ctx, tr.Tx(), ledger.Spec{
			BusinessID: p.BusinessID, Kind: ledger.KindReversal, IdempotencyKey: "payout-rev:" + p.IdempotencyKey,
			Memo: "payout reversal " + p.ID.String(),
			Lines: []ledger.Entry{
				ledger.Credit(ledger.AccountAvailable, amt),
				ledger.Debit(ledger.AccountPayout, amt),
			},
		}); err != nil {
			return err
		}
		bid := p.BusinessID
		return tr.Enqueue(ctx, EventPayoutFailed, &bid, nil, payoutEventPayload{
			PayoutID: p.ID.String(), Status: StatusFailed, AmountMinor: p.AmountMinor, Currency: p.Currency, Reason: reason,
		})
	}); err != nil {
		return err
	}
	_, err := s.repo.MarkFailed(ctx, p.ID, reason)
	return err
}

func (s *service) markCompleted(ctx context.Context, p db.Payout, providerRef, receipt string) error {
	var pr, rc *string
	if providerRef != "" {
		pr = &providerRef
	}
	if receipt != "" {
		rc = &receipt
	}
	if _, err := s.repo.MarkCompleted(ctx, p.ID, pr, rc); err != nil {
		return err
	}
	return s.repo.Tx(ctx, func(tr TxRepository) error {
		bid := p.BusinessID
		return tr.Enqueue(ctx, EventPayoutCompleted, &bid, nil, payoutEventPayload{
			PayoutID: p.ID.String(), Status: StatusCompleted, AmountMinor: p.AmountMinor, Currency: p.Currency,
		})
	})
}

// VerifyProcessing re-checks the provider for processing payouts and settles them (RFC §6h —
// verify-before-retry: never re-issue a transfer blind; ask the provider what happened first).
func (s *service) VerifyProcessing(ctx context.Context, batch int32) (int, error) {
	rows, err := s.repo.ListProcessing(ctx, batch)
	if err != nil {
		return 0, err
	}
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range rows {
		if p.ProviderRef == nil || *p.ProviderRef == "" {
			continue // nothing to verify yet; the next RunApproved re-attempts
		}
		res, verr := prov.VerifyTransfer(ctx, *p.ProviderRef)
		if verr != nil {
			continue
		}
		amt := money.New(p.AmountMinor, money.Currency(p.Currency))
		switch res.Status {
		case "completed":
			if err := s.markCompleted(ctx, p, *p.ProviderRef, res.ReceiptURL); err != nil {
				logging.FromContext(ctx, s.log).Error("verify complete failed", "payout", p.ID.String(), "err", err.Error())
				continue
			}
			n++
		case "failed":
			if err := s.reverseFailed(ctx, p, amt, res.FailReason); err != nil {
				logging.FromContext(ctx, s.log).Error("verify reverse failed", "payout", p.ID.String(), "err", err.Error())
				continue
			}
			n++
		}
	}
	return n, nil
}

// optUUID maps an optional uuid to pgtype.UUID for a nullable column.
func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

// ============================ payout PIN (C-08) ============================

func pinView(p db.PayoutPin, set bool) PinView {
	if !set {
		return PinView{}
	}
	at := iso(p.ChangedAt)
	return PinView{IsSet: true, ChangedAt: &at}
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

// PinStatus reports whether a payout PIN exists and when it last changed.
func (s *service) PinStatus(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[PinView] {
	p, set, err := s.repo.GetPin(ctx, businessID)
	if err != nil {
		return persist[PinView]("get pin", err)
	}
	return httpx.Ok(pinView(p, set), CodePinStatus)
}

// SetPin creates the payout PIN, or changes it when the current PIN is supplied correctly.
func (s *service) SetPin(ctx context.Context, businessID uuid.UUID, req SetPinReq) httpx.ServiceResult[PinView] {
	if !isFourDigits(req.NewPin) {
		return fail[PinView](CodePinInvalid)
	}
	cur, set, err := s.repo.GetPin(ctx, businessID)
	if err != nil {
		return persist[PinView]("get pin", err)
	}
	if set && !auth.VerifySecret(req.CurrentPin, cur.PinHash) {
		return fail[PinView](CodePinWrong)
	}
	hash, err := auth.HashSecret(req.NewPin)
	if err != nil {
		return persist[PinView]("hash pin", err)
	}
	saved, err := s.repo.UpsertPin(ctx, businessID, hash)
	if err != nil {
		return persist[PinView]("save pin", err)
	}
	return httpx.Ok(pinView(saved, true), CodePinSaved)
}

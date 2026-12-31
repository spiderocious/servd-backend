package payout

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/pinref"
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
	// pins issues/consumes PIN references + tracks lockouts (C-08 T0). nil ⇒ VerifyPin unavailable.
	pins *pinref.Store
	// now is the clock (tests inject one); the schedule is evaluated in Lagos time.
	now func() time.Time
	// accountChanged emits a best-effort outbox event when the default payout account changes (drives
	// the 16 "payout account changed" security email). Carries the previous → new account. nil ⇒ off.
	accountChanged func(ctx context.Context, businessID uuid.UUID, payload any)
}

// SetAccountChangedEvent wires the best-effort payout-account-changed outbox emitter (16 email). nil
// is ignored. Set at the composition root to a standalone pool enqueue.
func (s *service) SetAccountChangedEvent(fn func(ctx context.Context, businessID uuid.UUID, payload any)) {
	if fn != nil {
		s.accountChanged = fn
	}
}

// WithPinStore wires the PIN reference store.
func (s *service) WithPinStore(p *pinref.Store) *service {
	s.pins = p
	return s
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
func (s *service) Request(ctx context.Context, businessID uuid.UUID, req RequestReq) httpx.ServiceResult[PayoutView] {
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
	if minAmt, merr := s.balances.AutoPayoutMin(ctx, businessID, money.NGN); merr != nil {
		return persist[PayoutView]("read minimum", merr)
	} else if req.AmountMinor < minAmt {
		return fail[PayoutView](CodeBelowMinimum)
	}

	key := "po:" + uuid.NewString()
	note := strings.TrimSpace(req.Note)
	if len([]rune(note)) > 140 {
		return failFields[PayoutView](CodeValidation, map[string]string{"note": "keep it under 140 characters"})
	}
	var notePtr *string
	if note != "" {
		notePtr = &note
	}
	var by pgtype.UUID
	if req.RequestedBy != nil && *req.RequestedBy != uuid.Nil {
		by = pgtype.UUID{Bytes: *req.RequestedBy, Valid: true}
	}
	created, err := s.repo.CreatePayout(ctx, db.CreatePayoutParams{
		BusinessID: businessID, PayoutAccountID: optUUID(&acctID), AmountMinor: req.AmountMinor,
		Currency: string(money.NGN), Status: StatusRequested, IdempotencyKey: key,
		RequestedBy: by, Note: notePtr,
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
	s.nameRequesters(ctx, businessID, out)
	return httpx.Ok(out, CodePayoutList)
}

// nameRequesters fills "Requested by" display names in place with ONE users read (best-effort: a lookup
// failure leaves the id without a name, never fails the list).
func (s *service) nameRequesters(ctx context.Context, businessID uuid.UUID, views []PayoutView) {
	seen := map[uuid.UUID]bool{}
	var ids []uuid.UUID
	for _, v := range views {
		if v.RequestedBy == nil {
			continue
		}
		if id, err := uuid.Parse(v.RequestedBy.ID); err == nil && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	names, err := s.repo.UserNames(ctx, businessID, ids)
	if err != nil {
		return
	}
	for i := range views {
		if views[i].RequestedBy == nil {
			continue
		}
		if id, err := uuid.Parse(views[i].RequestedBy.ID); err == nil {
			views[i].RequestedBy.Name = names[id]
		}
	}
}

// RequestAsManager lets a staff member with the request-payouts permission ASK for a payout. Allowed only
// while the owner's "Managers can request payouts" preference is on. The payout lands in "Awaiting approval";
// money moves only after an owner approves it with their PIN.
func (s *service) RequestAsManager(ctx context.Context, businessID uuid.UUID, req RequestReq) httpx.ServiceResult[PayoutView] {
	on, err := s.repo.ManagersCanRequest(ctx, businessID)
	if err != nil {
		return persist[PayoutView]("read manager-request setting", err)
	}
	if !on {
		return fail[PayoutView](CodeManagersCannotRequest)
	}
	return s.Request(ctx, businessID, req)
}

func (s *service) GetPayout(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[PayoutView] {
	p, found, err := s.repo.GetPayout(ctx, businessID, id)
	if err != nil {
		return persist[PayoutView]("get payout", err)
	}
	if !found {
		return fail[PayoutView](CodePayoutNotFound)
	}
	one := []PayoutView{toPayoutView(p)}
	s.nameRequesters(ctx, businessID, one)
	return httpx.Ok(one[0], CodePayoutDetail)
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
		// The hold draws money out of the restaurant's available funds into Servd's payout_clearing
		// (the in-flight float), sprint 015 §7c. available is credit-grown, so a DEBIT reduces it. The
		// money hasn't left the system yet — the second leg (payout_clearing → external) is posted on
		// provider success (markCompleted); on failure the hold is reversed (reverseFailed).
		if _, err := wallet.Post(ctx, tr.Tx(), wallet.Spec{
			BusinessID: p.BusinessID, Kind: wallet.JKindPayout, IdempotencyKey: "payout:" + p.IdempotencyKey,
			Memo: "payout " + p.ID.String(),
			Lines: []wallet.Entry{
				wallet.Debit(wallet.Business(p.BusinessID), wallet.KindAvailable, amt),
				wallet.Credit(wallet.Platform(), wallet.KindPayoutClearing, amt),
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
	bankCode, accountNumber, accountName, destID := "", "", "", ""
	if found {
		bankCode, accountNumber, accountName = acct.BankCode, acct.AccountNumber, acct.AccountName
		if acct.ProviderDestinationID != nil {
			destID = *acct.ProviderDestinationID // Bachs pd_...; nil (→ "") for Payshiga/Paystack (sprint 016)
		}
	}
	res, terr := prov.Transfer(ctx, providers.TransferReq{
		Reference: p.IdempotencyKey, Amount: amt, BankCode: bankCode,
		AccountNumber: accountNumber, AccountName: accountName, Narration: "Servd payout",
		ProviderDestinationID: destID,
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
		// reverse the hold: put the money back into the business available (credit it) and drain the
		// payout_clearing float (debit it) — the exact mirror of the hold, so failed funds return to
		// available immediately (sprint 015 §7c). Distinct idempotency key from the hold.
		if _, err := wallet.Post(ctx, tr.Tx(), wallet.Spec{
			BusinessID: p.BusinessID, Kind: wallet.JKindReversal, IdempotencyKey: "payout-rev:" + p.IdempotencyKey,
			Memo: "payout reversal " + p.ID.String(),
			Lines: []wallet.Entry{
				wallet.Credit(wallet.Business(p.BusinessID), wallet.KindAvailable, amt),
				wallet.Debit(wallet.Platform(), wallet.KindPayoutClearing, amt),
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
		// Second leg (sprint 015 §7c): the money has now left the system. Drain Servd's payout_clearing
		// float to external, so the clearing balance nets to zero for this payout. Idempotent on its own
		// key, so a VerifyProcessing re-settle of the same payout is a no-op. Platform-only post (no
		// business wallet involved) — BusinessID stays set for scoped attribution.
		amt := money.New(p.AmountMinor, money.Currency(p.Currency))
		if _, err := wallet.Post(ctx, tr.Tx(), wallet.Spec{
			BusinessID: p.BusinessID, Kind: wallet.JKindPayout, IdempotencyKey: "payout-sent:" + p.IdempotencyKey,
			Memo: "payout sent " + p.ID.String(),
			Lines: []wallet.Entry{
				wallet.Debit(wallet.Platform(), wallet.KindPayoutClearing, amt),
				wallet.Credit(wallet.Platform(), wallet.KindExternal, amt),
			},
		}); err != nil {
			return err
		}
		bid := p.BusinessID
		return tr.Enqueue(ctx, EventPayoutCompleted, &bid, nil, payoutEventPayload{
			PayoutID: p.ID.String(), Status: StatusCompleted, AmountMinor: p.AmountMinor, Currency: p.Currency,
		})
	})
}

// RunAutoPayouts creates + auto-approves a payout for every business with automatic payouts switched on
// whose available balance clears its configured minimum (sprint 015 §8). Each created payout rides the
// SAME request → approve → execute path as a manual one — RunAutoPayouts is just a machine requester
// that also approves (the business opted in via the scheme). Idempotency comes from the balance itself:
// once a payout holds the funds, the next tick sees a smaller available and won't re-create. A single
// business failing is logged and the loop continues. Returns how many payouts it created.
func (s *service) RunAutoPayouts(ctx context.Context, batch int32) (int, error) {
	cands, err := s.balances.ListAutoPayouts(ctx, money.NGN)
	if err != nil {
		return 0, err
	}
	clock := s.now
	if clock == nil {
		clock = time.Now
	}
	n := 0
	for i, c := range cands {
		if int32(i) >= batch {
			break
		}
		// Schedule: only on the chosen day(s), once the chosen Lagos time has passed, once per period.
		due, period := wallet.AutoPayoutDue(c.Policy, clock())
		if !due {
			continue
		}
		minAmt := c.Policy.MinAmountMinor
		if minAmt < 1 {
			minAmt = 1
		}
		if c.Spendable.Amount() < minAmt {
			continue // not enough cleared to pay out yet — retried on the next tick the same day
		}
		acctID, perr := uuid.Parse(strings.TrimSpace(c.Policy.AccountID))
		if perr != nil {
			logging.FromContext(ctx, s.log).Warn("auto-payout: bad account id in scheme",
				"business", c.BusinessID.String(), "accountId", c.Policy.AccountID)
			continue
		}
		// Request the full spendable balance to the configured account.
		res := s.Request(ctx, c.BusinessID, RequestReq{AccountID: acctID.String(), AmountMinor: c.Spendable.Amount()})
		if !res.IsOk() {
			logging.FromContext(ctx, s.log).Warn("auto-payout: request rejected",
				"business", c.BusinessID.String(), "code", res.Failure().Code.Identity)
			continue
		}
		pid, perr := uuid.Parse(res.Value().ID)
		if perr != nil {
			continue
		}
		// The payout exists: stamp the period NOW, so a failed approval can never make the next tick create a second
		// payout for the same period (the owner can still approve the one that exists).
		if merr := s.balances.MarkAutoPayoutRan(ctx, c.WalletID, period); merr != nil {
			logging.FromContext(ctx, s.log).Error("auto-payout: could not stamp period",
				"business", c.BusinessID.String(), "period", period, "err", merr.Error())
		}
		// Auto-approve it: the business opted in via the scheme, so the system approves on its behalf. The approver is
		// the SYSTEM (nil → approved_by NULL; the column references users, and a business id is not a user).
		ap := s.ApprovePayout(ctx, c.BusinessID, pid, uuid.Nil)
		if !ap.IsOk() {
			logging.FromContext(ctx, s.log).Warn("auto-payout: approve failed",
				"business", c.BusinessID.String(), "payout", pid.String(), "code", ap.Failure().Code.Identity)
			continue
		}
		logging.FromContext(ctx, s.log).Info("auto-payout created",
			"business", c.BusinessID.String(), "payout", pid.String(), "period", period, "amountMinor", c.Spendable.Amount())
		n++
	}
	return n, nil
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
	// Changing an existing PIN is authorised at the route by the pinref guard (purpose payout.pin-change);
	// the service only validates the shape of the new PIN and stores it.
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

// HasPin reports whether the business has set a payout PIN (the pinref guard's lookup).
func (s *service) HasPin(ctx context.Context, businessID string) (bool, error) {
	id, err := uuid.Parse(businessID)
	if err != nil {
		return false, err
	}
	_, set, err := s.repo.GetPin(ctx, id)
	return set, err
}

// VerifyPin is the ONE place a PIN is checked (C-08 T0): a wrong PIN counts toward the lockout (5 / 15 min),
// a correct one clears it and mints a short-lived, single-use reference bound to this business/user/session and
// the requested purpose. The reference — never the PIN — is what protected routes take.
func (s *service) VerifyPin(ctx context.Context, businessID, userID, sessionID uuid.UUID, req VerifyPinReq) httpx.ServiceResult[PinRefView] {
	if s.pins == nil {
		return httpx.Err[PinRefView](httpx.NewFailure(CodePersist).WithDiagnostic("pin store not configured"))
	}
	if !pinref.ValidPurpose(req.Purpose) {
		return failFields[PinRefView](CodeValidation, map[string]string{"purpose": "unknown purpose"})
	}
	biz, user := businessID.String(), userID.String()
	if locked, _, err := s.pins.Locked(ctx, biz, user); err != nil {
		return persist[PinRefView]("pin lock check", err)
	} else if locked {
		return httpx.Err[PinRefView](httpx.NewFailure(pinref.CodeLocked))
	}
	cur, set, err := s.repo.GetPin(ctx, businessID)
	if err != nil {
		return persist[PinRefView]("get pin", err)
	}
	if !set {
		return httpx.Err[PinRefView](httpx.NewFailure(pinref.CodeNotSet))
	}
	if !isFourDigits(req.Pin) || !auth.VerifySecret(req.Pin, cur.PinHash) {
		locked, _, ferr := s.pins.Fail(ctx, biz, user)
		if ferr != nil {
			return persist[PinRefView]("pin fail count", ferr)
		}
		if locked {
			return httpx.Err[PinRefView](httpx.NewFailure(pinref.CodeLocked))
		}
		return fail[PinRefView](CodePinWrong)
	}
	_ = s.pins.Reset(ctx, biz, user)
	ref, err := s.pins.Issue(ctx, pinref.Scope{BusinessID: biz, UserID: user, SessionID: sessionID.String(), Purpose: req.Purpose})
	if err != nil {
		return persist[PinRefView]("issue pin ref", err)
	}
	return httpx.Ok(PinRefView{PinRef: ref, ExpiresInSeconds: int(s.pins.TTL.Seconds())}, CodePinVerified)
}

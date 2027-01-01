package payment

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// Settle-path sentinels carried out of the settle tx so the caller maps them to the right code
// (not the generic persist 500). They never leak past RecordCash.
var (
	errAlreadyPaid = errors.New("payment: order already paid (locked re-check)")
	errOrderGone   = errors.New("payment: order vanished before settle lock")
	errOrderVoided = errors.New("payment: order is cancelled")

	errRefundNotFound         = errors.New("payment: refund target not found")
	errRefundNotRefundable    = errors.New("payment: payment not in a refundable state")
	errRefundBadAmount        = errors.New("payment: refund amount must be positive")
	errRefundTooMuch          = errors.New("payment: refund exceeds remaining refundable amount")
	errRefundChargeRefMissing = errors.New("payment: charge id not yet captured for this provider's refund")
)

// isOnePaymentPerOrderViolation is the ONE unique violation that means "this order was already settled": the
// partial unique index on payments (one successful payment per order). Any other unique violation (a wallet,
// a journal key) is a different problem and must not be reported to the cashier as "already paid".
func isOnePaymentPerOrderViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_payment_one_successful_per_order"
}

type service struct {
	repo        Repository
	provider    Provider
	orders      OrderLookup
	guestOrders GuestOrderLookup // FLAG-23: resolves a guest's (token, ref) to an order
	raw         RawCapture
	sched       PollScheduler // poll-first backoff schedule for on-demand verify; may be nil (no-op)
	// cardSetupHook routes a card-setup-completion webhook (Bachs payment_method.saved) to the
	// subscription module, which owns card-on-file lifecycle (sprint 016). nil ⇒ such events are just
	// acked (no subscriber). Wired at the composition root to subscription.HandleCardSetupWebhook.
	cardSetupHook func(ctx context.Context, ev providers.WebhookEvent) error
	log           *slog.Logger
}

// WithCardSetupHook wires the subscription module's card-setup-completion handler (sprint 016).
func (s *service) WithCardSetupHook(h func(ctx context.Context, ev providers.WebhookEvent) error) *service {
	s.cardSetupHook = h
	return s
}

func NewService(repo Repository, provider Provider, orders OrderLookup, guestOrders GuestOrderLookup, raw RawCapture, log *slog.Logger) *service {
	return &service{repo: repo, provider: provider, orders: orders, guestOrders: guestOrders, raw: raw, log: log}
}

// WithScheduler wires the poll-first backoff scheduler (composition root). Without it, on-demand
// verify still verifies once but doesn't arm a background poll (the reconcile backstop still runs).
func (s *service) WithScheduler(p PollScheduler) *service { s.sched = p; return s }

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// orderVAT reads an order's frozen tax_total_minor inside the caller's tx, so the VAT split in a
// capture/refund post is transactional with the money move. Returns 0 for a nil order id or an order
// with no tax (and on any read error — a missing VAT line must never block settling a paid order; the
// fee/net split still balances, and the worst case is VAT folded into net, the pre-sprint behaviour).
func orderVAT(ctx context.Context, tx interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, orderID *uuid.UUID) money.Money {
	if orderID == nil {
		return money.Zero(money.NGN)
	}
	var vat int64
	var cur string
	if err := tx.QueryRow(ctx, `SELECT tax_total_minor + COALESCE((SELECT SUM((l->'amount'->>'amount')::bigint) FROM jsonb_array_elements(tax_lines) l WHERE l->>'type' = 'included'), 0), currency FROM orders WHERE id = $1`, *orderID).Scan(&vat, &cur); err != nil {
		return money.Zero(money.NGN)
	}
	if vat < 0 {
		vat = 0
	}
	return money.New(vat, money.Currency(cur))
}

// feeOn returns Servd's platform cut on a minor-unit amount, truncating integer division — the one
// place the 3% (platformFeeBps) split is computed, used symmetrically by capture and refund so the
// fee a refund reverses matches the fee the capture took to the minor unit.
func feeOn(amountMinor int64) int64 { return amountMinor * platformFeeBps / 10000 }

// captureLines builds the balanced sale post for an order total (sprint 015 §7a/§7b), re-posted
// cross-wallet so Servd's fee and VAT are REAL on the platform's books and card money lands in the
// restaurant's PENDING wallet (not instantly withdrawable). The split of gross is: net → the business
// (fee and vat removed); fee → platform fee_revenue; vat → platform tax_held. source selects the path:
//
//	CARD (netKind=pending): external → provider_clearing (gross), then provider_clearing shares out →
//	   pending(net) + fee_revenue(fee) + tax_held(vat). The two provider_clearing lines net out, so the
//	   effect is the real distribution while recording that Servd briefly held the PSP funds.
//	CASH (netKind=available): cash → available(net) + fee_revenue(fee) + tax_held(vat). No clearing step;
//	   cash is already in hand, so the net is immediately withdrawable.
//
// vat is the order's frozen tax_total (0 for a non-order/taxless sale). fee is feeOn(gross). net =
// gross − fee − vat. A zero-amount line is omitted (truncated fee, zero VAT) so the post never carries
// a 0 line (keeps BUG-05 behaviour). A ₦0 gross posts nothing. source is "card" or "cash".
// captureLines builds the balanced capture journal for a paid order, routed by payment METHOD (RFC
// §3a/§3b + the per-method clearing windows §5a):
//   - card     → provider mirror (external→provider_clearing→…) and the net lands in PENDING, because card
//     funds settle to Servd at T+1 and can chargeback (clearing_window card=24h, swept later).
//   - transfer → same provider mirror, but the net lands straight in AVAILABLE: a bank transfer is already
//     in Servd's account on clear, so its clearing window is 0 (§5a) — holding it in pending
//     would wrongly make a transfer customer's money un-withdrawable for a day.
//   - cash     → no provider; sourced from the business `cash` drawer, net straight to AVAILABLE.
//
// Fee + VAT always split to Servd (fee_revenue / tax_held) regardless of method.
func captureLines(businessID uuid.UUID, method string, gross, vat money.Money) []wallet.Entry {
	if gross.Amount() <= 0 {
		return nil
	}
	cur := gross.Currency()
	biz := wallet.Business(businessID)
	plat := wallet.Platform()
	feeMinor := feeOn(gross.Amount())
	vatMinor := vat.Amount()
	if vatMinor < 0 {
		vatMinor = 0
	}
	netMinor := gross.Amount() - feeMinor - vatMinor
	// Defensive: fee+vat can never exceed gross for a well-formed order, but if a bad tax made net ≤ 0
	// we drop the vat line into net rather than emit a negative/zero net (the post must stay valid).
	if netMinor <= 0 {
		netMinor = gross.Amount() - feeMinor
		vatMinor = 0
		if netMinor <= 0 {
			netMinor = gross.Amount()
			feeMinor = 0
		}
	}

	var lines []wallet.Entry
	// Provider-settled methods (card, transfer) enter through the PSP clearing mirror; cash is a drawer.
	switch method {
	case MethodCash:
		lines = append(lines, wallet.Debit(biz, wallet.KindCash, gross))
	default: // card + transfer both clear through the provider
		lines = append(lines,
			wallet.Debit(plat, wallet.KindExternal, gross),
			wallet.Credit(plat, wallet.KindProviderClearing, gross),
			wallet.Debit(plat, wallet.KindProviderClearing, gross),
		)
	}
	// Only CARD waits out a clearing window in pending; transfer + cash are cleared on arrival.
	netKind := wallet.KindAvailable
	if method == MethodCard {
		netKind = wallet.KindPending
	}
	lines = append(lines, wallet.Credit(biz, netKind, money.New(netMinor, cur)))
	if feeMinor > 0 {
		lines = append(lines, wallet.Credit(plat, wallet.KindFeeRevenue, money.New(feeMinor, cur)))
	}
	if vatMinor > 0 {
		lines = append(lines, wallet.Credit(plat, wallet.KindTaxHeld, money.New(vatMinor, cur)))
	}
	return lines
}

// apportionRefund splits a refund amount across an order's lines in proportion to each line's total
// (#19), so the sales report can show per-item refunds. The lines arrive largest-first; each gets
// floor(amt * lineTotal / sumTotals) and the rounding remainder is added to the first (largest)
// line, so the per-line amounts sum EXACTLY to amt — no minor unit is lost or invented. A line that
// is refunded in full (its whole total) carries its full qty; a partial value split carries qty 0
// (the attribution is by value, since the UI doesn't pick line quantities). A zero-amount line is
// skipped. With no lines (or zero totals) it returns nothing — the payment-level refund still stands.
func apportionRefund(refundID, paymentID uuid.UUID, orderID *uuid.UUID, amt int64, lines []RefundableLine) []RefundLineWrite {
	var sum int64
	for _, l := range lines {
		sum += l.LineTotalMinor
	}
	if amt <= 0 || sum <= 0 || len(lines) == 0 {
		return nil
	}
	out := make([]RefundLineWrite, 0, len(lines))
	var assigned int64
	for _, l := range lines {
		share := amt * l.LineTotalMinor / sum // floor
		assigned += share
		out = append(out, RefundLineWrite{
			RefundID: refundID, PaymentID: paymentID, OrderID: orderID, OrderLineID: l.OrderLineID,
			ItemID: l.ItemID, ItemName: l.ItemName, AmountMinor: share,
		})
	}
	// Remainder (amt - sum of floors) goes on the largest line (index 0), keeping the total exact.
	if rem := amt - assigned; rem > 0 {
		out[0].AmountMinor += rem
	}
	// Qty: a line refunded for its whole total gets its full qty; otherwise qty 0 (value-only split).
	for i := range out {
		if out[i].AmountMinor == lines[i].LineTotalMinor {
			out[i].Qty = lines[i].Qty
		}
	}
	// Drop zero-amount lines (a tiny refund can floor some lines to 0).
	kept := out[:0]
	for _, w := range out {
		if w.AmountMinor > 0 {
			kept = append(kept, w)
		}
	}
	return kept
}

// refundLines builds the balanced reversal for a refund (sprint 015 §7c), symmetric to captureLines.
// The capture split gross into net→business + fee→platform fee_revenue + vat→platform tax_held, so a
// refund of `amt` gives each portion BACK: the fee slice from fee_revenue, the vat slice from tax_held,
// the net slice out of the business available, and credits the full amt to external (money to the payer).
// This keeps every wallet exactly where it started on a full refund.
//
//	Debit(platform fee_revenue, feeForThis)  — hand the fee back (omitted if 0)
//	Debit(platform tax_held,    vatForThis)  — hand the VAT back (omitted if 0)
//	Debit(business available,   amt-fee-vat) — reverse the net the restaurant received
//	Credit(platform external,   amt)         — the full amount back to the payer
//
// feeForThis / vatForThis true up on the COMPLETING refund (remaining = original − already-reversed) so
// the cumulative fee/vat reversed equals exactly what capture took, even under integer truncation. On a
// partial they are proportional to this slice. vatTotal is the order's frozen tax (0 for a taxless sale).
// A ₦0 slice on any component is omitted (keeps every line positive).
func refundLines(businessID uuid.UUID, cur money.Currency, gross, vatTotal, prior, amt int64) (lines []wallet.Entry, feeForThis, vatForThis int64) {
	lines, feeForThis, vatForThis, _ = refundLinesSplit(businessID, cur, gross, vatTotal, prior, amt, 0)
	return lines, feeForThis, vatForThis
}

// refundLinesSplit is refundLines with a pending budget: for a CARD payment still in its clearing window
// the net lives in the business PENDING wallet (capture credits it there), so up to pendingBudget of the net
// is debited from pending first and only the rest from available. pendingUsed is returned so a provider
// failure can put the same buckets back. pendingBudget 0 reproduces the old behaviour exactly.
func refundLinesSplit(businessID uuid.UUID, cur money.Currency, gross, vatTotal, prior, amt, pendingBudget int64) (lines []wallet.Entry, feeForThis, vatForThis, pendingUsed int64) {
	// fee + vat are both tracked by CUMULATIVE share so the slices sum to EXACTLY the originals under
	// integer truncation (a per-slice floor drifts by a minor unit — caught by the round-trip test).
	// Each slice = cumulative(prior+amt) − cumulative(prior); the completing refund (prior+amt ≥ gross)
	// trues up to the full original because the cumulative at gross equals the original.
	if prior+amt >= gross {
		feeForThis = feeOn(gross) - feeOn(prior)
		vatForThis = vatTotal - proRata(vatTotal, prior, gross)
	} else {
		feeForThis = feeOn(prior+amt) - feeOn(prior)
		vatForThis = proRata(vatTotal, prior+amt, gross) - proRata(vatTotal, prior, gross)
	}
	netForThis := amt - feeForThis - vatForThis
	if netForThis < 0 { // defensive: never emit a negative net line
		netForThis = amt - feeForThis
		vatForThis = 0
	}
	biz := wallet.Business(businessID)
	plat := wallet.Platform()
	lines = make([]wallet.Entry, 0, 4)
	if feeForThis > 0 {
		lines = append(lines, wallet.Debit(plat, wallet.KindFeeRevenue, money.New(feeForThis, cur)))
	}
	if vatForThis > 0 {
		lines = append(lines, wallet.Debit(plat, wallet.KindTaxHeld, money.New(vatForThis, cur)))
	}
	if netForThis > 0 {
		pendingUsed = pendingBudget
		if pendingUsed > netForThis {
			pendingUsed = netForThis
		}
		if pendingUsed < 0 {
			pendingUsed = 0
		}
		if pendingUsed > 0 {
			lines = append(lines, wallet.Debit(biz, wallet.KindPending, money.New(pendingUsed, cur)))
		}
		if rest := netForThis - pendingUsed; rest > 0 {
			lines = append(lines, wallet.Debit(biz, wallet.KindAvailable, money.New(rest, cur)))
		}
	}
	lines = append(lines, wallet.Credit(plat, wallet.KindExternal, money.New(amt, cur)))
	return lines, feeForThis, vatForThis, pendingUsed
}

// proRata returns floor(total * part / whole) with whole>0 (0 when whole<=0). Used to split VAT across
// a partial refund in proportion to the slice, matching how feeOn truncates.
func proRata(total, part, whole int64) int64 {
	if whole <= 0 || total <= 0 || part <= 0 {
		return 0
	}
	return total * part / whole
}

// ============================ initiate (pay-before / pay-at-table card|transfer) ============================

// InitiateCharge creates a PENDING payment and asks the provider for a hosted link/VA (RFC §6b).
// Money is captured later on the charge.success webhook, never here — the kitchen already cooks
// (pay-after) or the guest is sent to the hosted page (pay-before). Staff-initiated: the caller
// already holds the businessID + orderID.
func (s *service) InitiateCharge(ctx context.Context, businessID uuid.UUID, req InitiateChargeReq) httpx.ServiceResult[PaymentView] {
	orderID, err := uuid.Parse(strings.TrimSpace(req.OrderID))
	if err != nil {
		return failFields[PaymentView](CodeValidation, map[string]string{"orderId": "invalid"})
	}
	info, found, err := s.orders.Lookup(ctx, businessID, orderID)
	if err != nil {
		return persist[PaymentView]("lookup order", err)
	}
	if !found {
		return fail[PaymentView](CodeOrderNotFound)
	}
	return s.initiateFor(ctx, info, req.Email, req.Method)
}

// InitiateGuestCharge is the guest-facing counterpart (FLAG-23): a guest holding their table token +
// order ref initiates the charge themselves, so "Pay now" creates a REAL pending PaymentRow and
// returns a real hostedUrl. The subsequent provider webhook then has a payment to find and actually
// flips the order to paid (before this, the guest flow posted a synthetic ref the webhook no-op'd).
// The order is guarded to the token's business + table by ResolveGuestOrder.
func (s *service) InitiateGuestCharge(ctx context.Context, tableToken string, req GuestChargeReq) httpx.ServiceResult[PaymentView] {
	if strings.TrimSpace(req.Ref) == "" {
		return failFields[PaymentView](CodeValidation, map[string]string{"ref": "required"})
	}
	if s.guestOrders == nil {
		return persist[PaymentView]("guest orders", errors.New("guest order lookup not configured"))
	}
	info, found, err := s.guestOrders.ResolveGuestOrder(ctx, tableToken, req.Ref)
	if err != nil {
		return persist[PaymentView]("resolve guest order", err)
	}
	if !found {
		return fail[PaymentView](CodeOrderNotFound)
	}
	return s.initiateFor(ctx, info, req.Email, req.Method)
}

// initiateFor is the shared pending-charge path for staff + guest initiation: guard already-paid,
// create the pending PaymentRow (so a provider failure still leaves an auditable attempt), ask the
// provider for the hosted link, and record the provider ref + hosted URL. The capture happens later
// on the webhook, never here.
func (s *service) initiateFor(ctx context.Context, info OrderInfo, email, method string) httpx.ServiceResult[PaymentView] {
	if info.PaymentState == "paid" {
		return fail[PaymentView](CodeAlreadyPaid)
	}
	if info.Status == "voided" {
		return fail[PaymentView](CodeOrderVoided)
	}
	if method != MethodCard && method != MethodTransfer {
		method = MethodCard
	}
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return persist[PaymentView]("select provider", err)
	}

	ref := newPaymentRef()
	// create the pending row first so a provider failure leaves an auditable attempt.
	var created db.Payment
	txErr := s.repo.Tx(ctx, func(tr TxRepository) error {
		p, err := tr.CreatePayment(ctx, db.CreatePaymentParams{
			Ref: ref, BusinessID: info.BusinessID, OrderID: pgtype.UUID{Bytes: info.ID, Valid: true},
			Provider: prov.Name(), Method: method, AmountMinor: info.TotalMinor, Currency: info.Currency,
			Status: StatusPending,
		})
		if err != nil {
			return err
		}
		created = p
		return nil
	})
	if txErr != nil {
		return persist[PaymentView]("create pending payment", txErr)
	}

	init, err := prov.CreateCharge(ctx, providers.ChargeReq{
		Reference: ref, Amount: money.New(info.TotalMinor, money.Currency(info.Currency)), Email: email,
		Metadata: map[string]string{"orderId": info.ID.String(), "paymentId": created.ID.String()},
	})
	if err != nil {
		return fail[PaymentView](CodeProviderDown)
	}
	// record the provider ref + hosted URL on the pending row.
	var hosted *string
	if init.HostedURL != "" {
		hosted = &init.HostedURL
	}
	if init.ProviderRef != "" {
		if err := s.repo.SetProviderRef(ctx, created.ID, init.ProviderRef, hosted); err != nil {
			return persist[PaymentView]("set provider ref", err)
		}
		created.ProviderRef = &init.ProviderRef
		created.HostedUrl = hosted
	}
	return httpx.Ok(toPaymentView(created), CodeChargeInitiated)
}

// ============================ record cash ============================

// RecordCash settles an order with staff-collected cash (RFC §6b): a successful payment + a ledger
// cash post + order→paid + order.paid SSE, all in one tx. No provider is involved.
func (s *service) RecordCash(ctx context.Context, businessID uuid.UUID, req RecordCashReq) httpx.ServiceResult[PaymentView] {
	orderID, err := uuid.Parse(strings.TrimSpace(req.OrderID))
	if err != nil {
		return failFields[PaymentView](CodeValidation, map[string]string{"orderId": "invalid"})
	}
	info, found, err := s.orders.Lookup(ctx, businessID, orderID)
	if err != nil {
		return persist[PaymentView]("lookup order", err)
	}
	if !found {
		return fail[PaymentView](CodeOrderNotFound)
	}
	if info.PaymentState == "paid" {
		return fail[PaymentView](CodeAlreadyPaid)
	}
	if info.Status == "voided" {
		return fail[PaymentView](CodeOrderVoided)
	}

	gross := money.New(info.TotalMinor, money.Currency(info.Currency))
	ref := newPaymentRef()
	var out db.Payment
	txErr := s.repo.Tx(ctx, func(tr TxRepository) error {
		// Re-check payment state UNDER a FOR UPDATE lock on the order row (BUG-01). The pre-tx Lookup
		// above is a fast-fail only; this is the authoritative guard. Two concurrent settles of the
		// same order serialise on this lock — the second reads 'paid' and bails with no second credit.
		state, ok, err := tr.LockOrderForSettle(ctx, businessID, orderID)
		if err != nil {
			return err
		}
		if !ok {
			return errOrderGone // vanished between Lookup and lock
		}
		if state == "paid" {
			return errAlreadyPaid
		}
		if state == "voided" {
			return errOrderVoided
		}
		p, err := tr.CreatePayment(ctx, db.CreatePaymentParams{
			Ref: ref, BusinessID: businessID, OrderID: pgtype.UUID{Bytes: orderID, Valid: true},
			Provider: "cash", Method: MethodCash, AmountMinor: info.TotalMinor, Currency: info.Currency,
			Status: StatusSuccessful,
		})
		if err != nil {
			return err
		}
		out = p
		// A free ₦0 order has no money to move — skip the ledger post (which would be an empty,
		// unbalanceable journal) and just flip the order to paid (BUG-05).
		vat := orderVAT(ctx, tr.Tx(), &orderID)
		if lines := captureLines(businessID, MethodCash, gross, vat); len(lines) > 0 {
			if _, err := wallet.Post(ctx, tr.Tx(), wallet.Spec{
				BusinessID: businessID, Kind: wallet.JKindCash, IdempotencyKey: "cash:" + p.ID.String(),
				Memo: "cash payment " + ref, OrderID: &orderID, PaymentID: &p.ID,
				Lines: lines,
			}); err != nil {
				return err
			}
		}
		if err := tr.SetOrderPaymentState(ctx, businessID, orderID, "paid"); err != nil {
			return err
		}
		return s.emitPaid(ctx, tr, info, p)
	})
	if txErr != nil {
		switch {
		case errors.Is(txErr, errAlreadyPaid):
			return fail[PaymentView](CodeAlreadyPaid)
		case errors.Is(txErr, errOrderGone):
			return fail[PaymentView](CodeOrderNotFound)
		case errors.Is(txErr, errOrderVoided):
			return fail[PaymentView](CodeOrderVoided)
		case isOnePaymentPerOrderViolation(txErr):
			// the partial unique index (one successful payment per order) rejected a racing
			// second settle that slipped past the lock check — same outcome as already-paid.
			return fail[PaymentView](CodeAlreadyPaid)
		}
		return persist[PaymentView]("record cash", txErr)
	}
	return httpx.Ok(toPaymentView(out), CodeCashRecorded)
}

// ============================ webhook capture ============================

// HandleWebhook is the SECONDARY settle channel (poll-first architecture): it verifies the
// signature, captures the raw body to Mongo, locates the payment the event names, and then triggers
// the SAME idempotent reconcile the worker poller runs — it does NOT settle on the webhook's own
// amount/word. So a missing, delayed, duplicated or forged-but-unsigned webhook changes nothing the
// poller wouldn't also do; a verified webhook merely makes settlement happen sooner. Acks 200 fast.
func (s *service) HandleWebhook(ctx context.Context, provider string, raw []byte, headers map[string]string) httpx.ServiceResult[struct{}] {
	// capture raw first (audit + replay), before trusting anything in it.
	if s.raw != nil {
		s.raw.Capture(ctx, provider, raw, headers)
	}
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return persist[struct{}]("select provider", err)
	}
	ev, err := prov.VerifyWebhook(ctx, raw, headers)
	if err != nil || !ev.Verified {
		return fail[struct{}](CodeWebhookBadSig)
	}

	// A card-setup-completion event (Bachs payment_method.saved) is not a charge — it belongs to the
	// subscription module (card-on-file lifecycle, sprint 016). Route it and ack; never try to find a
	// payment for it. A nil hook (no subscriber) just acks so the provider stops retrying.
	if ev.Kind == providers.WebhookKindCardSetupComplete {
		if s.cardSetupHook != nil {
			if herr := s.cardSetupHook(ctx, ev); herr != nil {
				return persist[struct{}]("card-setup webhook", herr)
			}
		}
		return httpx.Ok(struct{}{}, CodeWebhookAccepted)
	}

	// locate the payment by its provider ref (set at initiate) or our reference.
	pmt, found, err := s.repo.GetPaymentByProviderRef(ctx, prov.Name(), ev.ProviderID)
	if err != nil {
		return persist[struct{}]("find payment", err)
	}
	if !found && ev.Reference != "" {
		pmt, found, err = s.repo.GetPaymentByRef(ctx, ev.Reference)
		if err != nil {
			return persist[struct{}]("find payment by ref", err)
		}
	}
	if !found {
		// unknown payment — ack 200 so the provider stops retrying; nothing to do.
		return httpx.Ok(struct{}{}, CodeWebhookAccepted)
	}

	// The webhook is a nudge: re-verify against the provider and settle idempotently. We do NOT
	// trust the webhook body's amount/status — reconcilePayment polls VerifyCharge for the truth.
	if err := s.reconcilePayment(ctx, pmt); err != nil {
		return persist[struct{}]("reconcile from webhook", err)
	}
	return httpx.Ok(struct{}{}, CodeWebhookAccepted)
}

// ============================ poll-first reconcile (PRIMARY settle channel) ============================

// reconcilePayment is the single idempotent settle path that the worker reconcile ticker, the
// on-demand "I've paid" verify, and the webhook nudge ALL funnel through. It polls the provider for
// the charge's true status (VerifyCharge) and: on success runs captureSuccess (idempotent on the
// capture key — a duplicate is a no-op); on failure marks the payment failed; on still-pending does
// nothing and leaves it for the next poll. Clears the poll schedule once terminal.
func (s *service) reconcilePayment(ctx context.Context, pmt db.Payment) error {
	if pmt.Status != StatusPending {
		s.clearSchedule(ctx, pmt.Ref)
		return nil // already terminal — nothing to verify
	}
	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return err
	}
	// Prefer the provider ref we stored at initiate; fall back to our own reference.
	ref := pmt.Ref
	if pmt.ProviderRef != nil && *pmt.ProviderRef != "" {
		ref = *pmt.ProviderRef
	}
	res, err := prov.VerifyCharge(ctx, ref)
	if err != nil {
		return err // transient — the next poll retries; don't flip state on a verify error
	}
	switch res.Status {
	case "successful":
		// Amount guard (provider docs: match amount+currency before fulfilling). When the provider
		// surfaces a verified amount (res.Amount non-zero — e.g. a retrieved Bachs checkout), refuse
		// to capture if it differs from what Servd stored. Capturing on a mismatch would mark an order
		// paid for the wrong total; instead hold it, log loudly, and stop polling (the amount will not
		// change) so it surfaces for manual review rather than silently settling. Providers that don't
		// report a verified amount leave res.Amount zero and skip this check (unchanged behaviour).
		stored := money.New(pmt.AmountMinor, money.Currency(pmt.Currency))
		if !res.Amount.IsZero() && !res.Amount.Equal(stored) {
			s.log.Error("payment verified-amount mismatch — holding, not capturing",
				"ref", pmt.Ref, "paymentId", pmt.ID.String(),
				"stored", stored.String(), "provider", res.Amount.String(), "code", CodeAmountMismatch.Identity)
			s.clearSchedule(ctx, pmt.Ref) // amount won't change on re-poll; stop hammering
			return nil
		}
		ev := providers.WebhookEvent{
			ProviderID: res.ProviderRef, ChargeID: res.ChargeID, Amount: stored, Auth: res.Auth, // #18 method detail; ChargeID = refund key (sprint 016)
		}
		if err := s.captureSuccess(ctx, pmt, ev); err != nil {
			return err
		}
		s.clearSchedule(ctx, pmt.Ref)
	case "failed":
		_ = s.repo.Tx(ctx, func(tr TxRepository) error {
			if _, ok, _ := tr.MarkFailed(ctx, pmt.ID); ok {
				bizID := pmt.BusinessID
				_ = tr.Enqueue(ctx, EventPaymentFailed, &bizID, nil, map[string]string{"paymentId": pmt.ID.String()})
			}
			return nil
		})
		s.clearSchedule(ctx, pmt.Ref)
	default:
		// still pending — leave it; the schedule/backstop polls again.
	}
	return nil
}

// VerifyNow is the on-demand "I've paid" / status path: verify the payment immediately, settle if
// the provider says successful, and — if still pending — arm the backoff poll schedule so the worker
// keeps checking with widening intervals until it settles or the schedule expires (after which the
// UI returns to the "I've paid?" state and the user can re-arm). Tenant-scoped.
func (s *service) VerifyNow(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[PaymentView] {
	pmt, found, err := s.repo.GetPayment(ctx, businessID, id)
	if err != nil {
		return persist[PaymentView]("get payment", err)
	}
	if !found {
		return fail[PaymentView](CodePaymentNotFound)
	}
	if pmt.Status == StatusPending {
		if err := s.reconcilePayment(ctx, pmt); err != nil {
			// a verify hiccup shouldn't fail the whole status read — return stored state, armed poll.
			s.armSchedule(ctx, pmt.Ref)
			return httpx.Ok(toPaymentView(pmt), CodePaymentDetail)
		}
		// re-read for the possibly-updated state.
		if updated, ok, _ := s.repo.GetPayment(ctx, businessID, id); ok {
			pmt = updated
		}
		if pmt.Status == StatusPending {
			s.armSchedule(ctx, pmt.Ref) // still pending → keep polling in the background
		}
	}
	return httpx.Ok(toPaymentView(pmt), CodePaymentDetail)
}

// VerifyNowByRef is the PUBLIC guest "I've paid" path: the guest holds the payment ref (the
// unguessable SV-PAY-… handle returned by Pay-now, same posture as the order tracker), not a
// businessID. Verify immediately, arm the poll if still pending, return the guest-safe state.
func (s *service) VerifyNowByRef(ctx context.Context, ref string) httpx.ServiceResult[PaymentView] {
	pmt, found, err := s.repo.GetPaymentByRef(ctx, strings.TrimSpace(ref))
	if err != nil {
		return persist[PaymentView]("get payment by ref", err)
	}
	if !found {
		return fail[PaymentView](CodePaymentNotFound)
	}
	if pmt.Status == StatusPending {
		if err := s.reconcilePayment(ctx, pmt); err != nil {
			s.armSchedule(ctx, pmt.Ref)
			return httpx.Ok(toPaymentView(pmt), CodePaymentDetail)
		}
		if updated, ok, _ := s.repo.GetByID(ctx, pmt.ID); ok {
			pmt = updated
		}
		if pmt.Status == StatusPending {
			s.armSchedule(ctx, pmt.Ref)
		}
	}
	return httpx.Ok(toPaymentView(pmt), CodePaymentDetail)
}

// ReconcilePending is the worker's poll-first pass. It settles the refs the on-demand schedule says
// are due (the tight, user-initiated cadence) AND sweeps a backstop of pending rows older than the
// cutoff (self-healing: catches anything the schedule lost to a restart). Returns how many it
// reconciled. Each payment is handled independently; one failure never blocks the batch.
func (s *service) ReconcilePending(ctx context.Context, batch int32, backstopOlderThan time.Duration) (int, error) {
	seen := map[uuid.UUID]bool{}
	n := 0
	// 1) schedule-driven (user tapped "I've paid"): poll the refs whose next check is due.
	if s.sched != nil {
		if refs, err := s.sched.Due(ctx, int(batch)); err == nil {
			for _, ref := range refs {
				pmt, found, err := s.repo.GetPaymentByRef(ctx, ref)
				if err != nil || !found {
					s.clearSchedule(ctx, ref)
					continue
				}
				if seen[pmt.ID] {
					continue
				}
				seen[pmt.ID] = true
				if err := s.reconcilePayment(ctx, pmt); err == nil {
					n++
				}
			}
		}
	}
	// 2) backstop sweep: pending rows older than the cutoff, regardless of schedule.
	rows, err := s.repo.ListPendingToReconcile(ctx, time.Now().Add(-backstopOlderThan), batch)
	if err != nil {
		return n, err
	}
	for _, pmt := range rows {
		if seen[pmt.ID] {
			continue
		}
		seen[pmt.ID] = true
		if err := s.reconcilePayment(ctx, pmt); err == nil {
			n++
		}
	}
	return n, nil
}

// --- poll-schedule helpers (no-op when no scheduler is wired) ---

func (s *service) armSchedule(ctx context.Context, ref string) {
	if s.sched != nil {
		if err := s.sched.Arm(ctx, ref); err != nil {
			s.log.Warn("arm poll schedule failed", "ref", ref, "err", err.Error())
		}
	}
}

func (s *service) clearSchedule(ctx context.Context, ref string) {
	if s.sched != nil {
		_ = s.sched.Clear(ctx, ref)
	}
}

// captureSuccess runs the idempotent sale capture in one tx. MarkSuccessful only touches a pending
// row, so a duplicate webhook (ok=false) short-circuits with no second ledger post.
func (s *service) captureSuccess(ctx context.Context, pmt db.Payment, ev providers.WebhookEvent) error {
	return s.repo.Tx(ctx, func(tr TxRepository) error {
		providerRef := ev.ProviderID
		// fee_minor is Servd's fee on this payment (what the ledger books to fee_revenue), NOT the gross paid: this call
		// used to pass the gross amount, so every captured card payment showed a fee equal to its whole amount (QA 2027-01-01).
		marked, ok, err := tr.MarkSuccessful(ctx, pmt.ID, &providerRef, feeOn(ev.Amount.Amount()), ev.Auth)
		if err != nil {
			return err
		}
		if !ok {
			return nil // already captured — idempotent
		}
		// Capture the refund-key charge id if the provider surfaced one (Bachs: the "ch_..." that differs
		// from the checkout_id in provider_ref). No-op for Payshiga/Paystack (ev.ChargeID empty). Sprint 016.
		if ev.ChargeID != "" {
			if err := tr.SetChargeRef(ctx, marked.ID, ev.ChargeID); err != nil {
				return err
			}
		}
		gross := money.New(marked.AmountMinor, money.Currency(marked.Currency))
		var orderID *uuid.UUID
		if marked.OrderID.Valid {
			oid := uuid.UUID(marked.OrderID.Bytes)
			orderID = &oid
		}
		vat := orderVAT(ctx, tr.Tx(), orderID)
		if lines := captureLines(marked.BusinessID, marked.Method, gross, vat); len(lines) > 0 {
			if _, err := wallet.Post(ctx, tr.Tx(), wallet.Spec{
				BusinessID: marked.BusinessID, Kind: wallet.JKindOrderCapture,
				IdempotencyKey: "capture:" + marked.ID.String(), Memo: "capture " + marked.Ref,
				OrderID: orderID, PaymentID: &marked.ID, Lines: lines,
			}); err != nil {
				return err
			}
		}
		if orderID != nil {
			if err := tr.SetOrderPaymentState(ctx, marked.BusinessID, *orderID, "paid"); err != nil {
				return err
			}
		}
		bizID := marked.BusinessID
		return tr.Enqueue(ctx, EventOrderPaid, &bizID, nil, orderPaidPayload{
			OrderID: orderIDString(marked), PaymentID: marked.ID.String(), PaymentState: "paid",
			Method: marked.Method, AmountMinor: marked.AmountMinor, Currency: marked.Currency,
		})
	})
}

// ============================ refund ============================

// Refund posts a reversal (RFC §6g) and flips the payment to refunded|partial, then asks the
// provider to send the money back. The ledger journal is keyed on a UNIQUE per-refund id (not on
// the amount — BUG-03), and the CUMULATIVE refunded total is re-checked under a FOR UPDATE lock on
// the payment, so two equal-amount partial refunds can't both post or both over-draw: the one that
// would exceed the payment total is rejected with refund_too_much, not silently swallowed as a
// 200 that pays the provider twice. The provider call runs AFTER the ledger commits; a provider
// failure reverses the just-posted journal so books and provider stay in step.
func (s *service) Refund(ctx context.Context, businessID uuid.UUID, req RefundReq) httpx.ServiceResult[PaymentView] {
	paymentID, err := uuid.Parse(strings.TrimSpace(req.PaymentID))
	if err != nil {
		return failFields[PaymentView](CodeValidation, map[string]string{"paymentId": "invalid"})
	}

	// A unique identity for THIS refund attempt — the ledger idempotency key, so each legitimate
	// refund posts its own journal (two equal partials no longer collide on an amount-folded key).
	refundID := uuid.New()

	// Which provider will actually send the refund — decided up front so the charge_ref guard can run
	// inside the tx (fail BEFORE posting a journal we'd have to reverse). Sprint 016.
	refundProvider, perr := s.provider.Payment(ctx)
	if perr != nil {
		return persist[PaymentView]("select provider", perr)
	}

	var (
		out         db.Payment
		amtMinor    int64
		feeForThis  int64  // fee portion reversed by this refund; threaded to reverseRefund
		vatForThis  int64  // VAT portion reversed by this refund; threaded to reverseRefund
		pendingUsed int64  // net taken from the business pending wallet (card still clearing); threaded to reverseRefund
		prevStatus  string // payment status before this refund (restored if the provider refuses it)
		prevOrder   string // order payment_state before this refund
		orderState  string
		orderIDOpt  *uuid.UUID
		pref        string // the id sent to the provider as the refund target
		cur         money.Currency
	)
	txErr := s.repo.Tx(ctx, func(tr TxRepository) error {
		pmt, found, err := tr.LockPaymentForUpdate(ctx, businessID, paymentID)
		if err != nil {
			return err
		}
		if !found {
			return errRefundNotFound
		}
		// charge_ref guard (sprint 016): a Bachs refund MUST target the "ch_..." charge id (charge_ref),
		// never the "chk_..." checkout_id in provider_ref. If it hasn't been captured yet (charge still
		// settling), fail cleanly here — before any journal is posted — so the refund can be retried once
		// it lands. Other providers refund on provider_ref and skip this.
		if refundProvider.Name() == "bachs" && (pmt.ChargeRef == nil || *pmt.ChargeRef == "") {
			return errRefundChargeRefMissing
		}
		if pmt.Status != StatusSuccessful && pmt.Status != StatusPartial {
			return errRefundNotRefundable
		}
		prevStatus = pmt.Status
		amtMinor = pmt.AmountMinor
		if req.AmountMinor != nil {
			amtMinor = *req.AmountMinor
		}
		if amtMinor <= 0 {
			return errRefundBadAmount
		}
		// Cumulative ceiling (read under the lock): prior refunds + this one must not exceed the
		// payment. This is what stops a duplicate equal-amount refund — once the first is counted,
		// the second would exceed the total and is rejected.
		prior, err := tr.SumRefundedMinor(ctx, pmt.ID)
		if err != nil {
			return err
		}
		if prior+amtMinor > pmt.AmountMinor {
			return errRefundTooMuch
		}
		cur = money.Currency(pmt.Currency)
		prevOrder = "paid"
		if prior > 0 {
			prevOrder = "partial"
		}

		if pmt.OrderID.Valid {
			oid := uuid.UUID(pmt.OrderID.Bytes)
			orderIDOpt = &oid
		}
		// The id the provider refunds on: charge_ref when present (Bachs's "ch_..."), else provider_ref
		// (Payshiga/Paystack's single id). The Bachs guard above guarantees charge_ref is set when it's
		// the active provider. Sprint 016.
		if pmt.ChargeRef != nil && *pmt.ChargeRef != "" {
			pref = *pmt.ChargeRef
		} else if pmt.ProviderRef != nil {
			pref = *pmt.ProviderRef
		}

		// Reverse the capture split cross-wallet (sprint 015 §7c): fee back from Servd fee_revenue, VAT
		// from Servd tax_held, net from the business available, full amt to external. prior (read under
		// the lock) lets the completing refund true fee + VAT up to exactly what capture took. vatTotal
		// is the order's frozen tax (0 for a taxless/non-order payment).
		vatTotal := orderVAT(ctx, tr.Tx(), orderIDOpt).Amount()
		// A card payment's net sits in the business PENDING wallet until the clearing sweep moves it to
		// available. Refund from pending first (QA decision 2026-12-31), then from available.
		var pendingBudget int64
		if pmt.Method == MethodCard {
			if pb, perr := wallet.NewReader(tr.Tx()).Pending(ctx, businessID, cur); perr == nil {
				pendingBudget = pb.Amount()
			}
		}
		lines, fee, vat, pUsed := refundLinesSplit(businessID, cur, pmt.AmountMinor, vatTotal, prior, amtMinor, pendingBudget)
		pendingUsed = pUsed
		feeForThis = fee
		vatForThis = vat
		if _, err := wallet.Post(ctx, tr.Tx(), wallet.Spec{
			BusinessID: businessID, Kind: wallet.JKindRefund, IdempotencyKey: "refund:" + refundID.String(),
			Memo:    "refund " + pmt.Ref,
			OrderID: orderIDOpt, PaymentID: &pmt.ID,
			Lines: lines,
		}); err != nil {
			return err
		}

		// fully refunded iff the cumulative total now equals the payment; else partial.
		status := StatusPartial
		orderState = "partial"
		if prior+amtMinor >= pmt.AmountMinor {
			status = StatusRefunded
			orderState = "refunded"
		}
		if err := tr.SetRefundStatus(ctx, businessID, pmt.ID, status); err != nil {
			return err
		}
		// #19: attribute this refund to the order's lines so the sales report can show per-item
		// refunds. The UI refunds a whole payment (or an amount), not picked lines, so the amount is
		// apportioned across the lines in proportion to each line's total, with the rounding remainder
		// on the largest line so the per-line amounts sum EXACTLY to amtMinor. Best-effort for a
		// payment with no order lines (e.g. a non-order payment) — it simply writes nothing.
		if orderIDOpt != nil {
			lines, lerr := tr.ListOrderLinesForPayment(ctx, pmt.ID)
			if lerr != nil {
				return lerr
			}
			for _, rl := range apportionRefund(refundID, pmt.ID, orderIDOpt, amtMinor, lines) {
				if werr := tr.InsertRefundLine(ctx, rl); werr != nil {
					return werr
				}
			}
		}
		if orderIDOpt != nil {
			if err := tr.SetOrderPaymentState(ctx, businessID, *orderIDOpt, orderState); err != nil {
				return err
			}
		}
		pmt.Status = status
		out = pmt
		bizID := businessID
		return tr.Enqueue(ctx, EventRefunded, &bizID, nil, refundPayload{
			OrderID: orderIDString(pmt), PaymentID: pmt.ID.String(), PaymentState: orderState,
			AmountMinor: amtMinor, Currency: pmt.Currency,
		})
	})
	if txErr != nil {
		switch {
		case errors.Is(txErr, errRefundNotFound):
			return fail[PaymentView](CodePaymentNotFound)
		case errors.Is(txErr, errRefundNotRefundable):
			return fail[PaymentView](CodeNotRefundable)
		case errors.Is(txErr, errRefundBadAmount):
			return fail[PaymentView](CodeBadAmount)
		case errors.Is(txErr, errRefundTooMuch):
			return fail[PaymentView](CodeRefundTooMuch)
		case errors.Is(txErr, errRefundChargeRefMissing):
			return fail[PaymentView](CodeRefundChargeRefMissing)
		case errors.Is(txErr, wallet.ErrOverdraw):
			return fail[PaymentView](CodeRefundFundsShort)
		}
		return persist[PaymentView]("refund", txErr)
	}

	// Ledger is committed. Now ask the provider (the same one the charge_ref guard checked) to actually
	// send the money. On failure, reverse the journal we just posted (keyed to this refund id) so books
	// match what the provider did. Reference is the per-refund UUID — Bachs requires a unique one; the
	// others ignore it. Sprint 016.
	if _, rerr := refundProvider.Refund(ctx, providers.RefundReq{
		ProviderRef: pref, Amount: money.New(amtMinor, cur), Reference: "refund-" + refundID.String(),
	}); rerr != nil {
		s.log.Error("refund: provider refused", "refund", refundID.String(), "payment", paymentID.String(), "provider", refundProvider.Name(), "err", rerr.Error())
		s.reverseRefund(ctx, businessID, refundID, cur, amtMinor, feeForThis, vatForThis, pendingUsed, paymentID, orderIDOpt, prevStatus, prevOrder)
		if providers.IsProviderClientError(rerr) {
			return fail[PaymentView](CodeRefundProviderDeclined) // the provider said no (4xx): not an outage, retrying will not help
		}
		return fail[PaymentView](CodeProviderDown)
	}
	return httpx.Ok(toPaymentView(out), CodeRefunded)
}

// reverseRefund undoes a refund journal whose provider call failed, keyed on the refund id so it is
// idempotent. It is the EXACT inverse of the refundLines post (sprint 015 §7c): put the fee back onto
// Servd fee_revenue, the VAT back onto Servd tax_held, the net back onto the business available, and
// take the full amt back out of external — not credit the whole amount to available, which would
// re-open the imbalance the split exists to prevent. Best-effort: a reversal failure is logged (the
// imbalance gauge also surfaces it), never masked as success — the caller already returns provider-down.
func (s *service) reverseRefund(ctx context.Context, businessID, refundID uuid.UUID, cur money.Currency, amtMinor, feeForThis, vatForThis, pendingUsed int64, paymentID uuid.UUID, orderID *uuid.UUID, prevStatus, prevOrder string) {
	biz := wallet.Business(businessID)
	plat := wallet.Platform()
	netForThis := amtMinor - feeForThis - vatForThis
	if netForThis < 0 {
		netForThis = amtMinor - feeForThis
		vatForThis = 0
	}
	lines := make([]wallet.Entry, 0, 4)
	if feeForThis > 0 {
		lines = append(lines, wallet.Credit(plat, wallet.KindFeeRevenue, money.New(feeForThis, cur)))
	}
	if vatForThis > 0 {
		lines = append(lines, wallet.Credit(plat, wallet.KindTaxHeld, money.New(vatForThis, cur)))
	}
	if netForThis > 0 {
		back := pendingUsed
		if back > netForThis {
			back = netForThis
		}
		if back > 0 {
			lines = append(lines, wallet.Credit(biz, wallet.KindPending, money.New(back, cur)))
		}
		if rest := netForThis - back; rest > 0 {
			lines = append(lines, wallet.Credit(biz, wallet.KindAvailable, money.New(rest, cur)))
		}
	}
	lines = append(lines, wallet.Debit(plat, wallet.KindExternal, money.New(amtMinor, cur)))
	err := s.repo.Tx(ctx, func(tr TxRepository) error {
		_, e := wallet.Post(ctx, tr.Tx(), wallet.Spec{
			BusinessID: businessID, Kind: wallet.JKindReversal, IdempotencyKey: "refund-rev:" + refundID.String(),
			Memo:      "refund reversal " + refundID.String(),
			PaymentID: &paymentID,
			Lines:     lines,
		})
		if e != nil {
			return e
		}
		// The ledger is back; put the bookkeeping back too, so a refund the provider refused leaves no trace in
		// the payment status, the order state or the per-item refund report (found by the real-Bachs QA run).
		if e := tr.DeleteRefundLines(ctx, refundID); e != nil {
			return e
		}
		if prevStatus != "" {
			if e := tr.SetRefundStatus(ctx, businessID, paymentID, prevStatus); e != nil {
				return e
			}
		}
		if orderID != nil && prevOrder != "" {
			if e := tr.SetOrderPaymentState(ctx, businessID, *orderID, prevOrder); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		s.log.Error("refund provider failed AND reversal failed — needs reconciliation",
			"refund", refundID.String(), "business", businessID.String(), "err", err.Error())
	}
}

// ============================ reads ============================

func (s *service) GetPayment(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[PaymentView] {
	p, found, err := s.repo.GetPayment(ctx, businessID, id)
	if err != nil {
		return persist[PaymentView]("get payment", err)
	}
	if !found {
		return fail[PaymentView](CodePaymentNotFound)
	}
	return httpx.Ok(toPaymentView(p), CodePaymentDetail)
}

func (s *service) ListForOrder(ctx context.Context, businessID, orderID uuid.UUID) httpx.ServiceResult[[]PaymentView] {
	rows, err := s.repo.ListForOrder(ctx, businessID, orderID)
	if err != nil {
		return persist[[]PaymentView]("list payments", err)
	}
	out := make([]PaymentView, 0, len(rows))
	for _, p := range rows {
		out = append(out, toPaymentView(p))
	}
	return httpx.Ok(out, CodePaymentList)
}

// ============================ helpers ============================

func (s *service) emitPaid(ctx context.Context, tr TxRepository, info OrderInfo, p db.Payment) error {
	bizID, brID := info.BusinessID, info.BranchID
	return tr.Enqueue(ctx, EventOrderPaid, &bizID, &brID, orderPaidPayload{
		OrderID: info.ID.String(), PaymentID: p.ID.String(), BranchID: brID.String(), PaymentState: "paid",
		Method: p.Method, AmountMinor: p.AmountMinor, Currency: p.Currency,
	})
}

func orderIDString(p db.Payment) string {
	if p.OrderID.Valid {
		return uuid.UUID(p.OrderID.Bytes).String()
	}
	return ""
}

// newPaymentRef mints an SV-PAY-… reference (RFC §3f.i).
func newPaymentRef() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	out := make([]byte, 8)
	for i := range b {
		out[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return "SV-PAY-" + string(out)
}

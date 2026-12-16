package payment

import (
	"context"
	"crypto/rand"
	"log/slog"
	"strings"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/ledger"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

type service struct {
	repo     Repository
	provider Provider
	orders   OrderLookup
	raw      RawCapture
	log      *slog.Logger
}

func NewService(repo Repository, provider Provider, orders OrderLookup, raw RawCapture, log *slog.Logger) *service {
	return &service{repo: repo, provider: provider, orders: orders, raw: raw, log: log}
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// captureLines builds the balanced sale post for an order total (RFC §6d.ii): debit the payment
// source (receivable/cash), credit available (net), tax_held (VAT), platform_fee (our cut). The VAT
// is not separated out here from the order's frozen tax (that refinement can read the order's
// tax_total); for the ledger's integrity today we split gross → fee + net, VAT folded into net, and
// keep the post balanced. A later pass threads the order's tax_total into a tax_held line.
func captureLines(sourceAccount string, gross money.Money) []ledger.Entry {
	feeMinor := gross.Amount() * platformFeeBps / 10000
	fee := money.New(feeMinor, gross.Currency())
	net := money.New(gross.Amount()-feeMinor, gross.Currency())
	return []ledger.Entry{
		ledger.Debit(sourceAccount, gross),
		ledger.Credit(ledger.AccountAvailable, net),
		ledger.Credit(ledger.AccountPlatformFee, fee),
	}
}

// ============================ initiate (pay-before / pay-at-table card|transfer) ============================

// InitiateCharge creates a PENDING payment and asks the provider for a hosted link/VA (RFC §6b).
// Money is captured later on the charge.success webhook, never here — the kitchen already cooks
// (pay-after) or the guest is sent to the hosted page (pay-before).
func (s *service) InitiateCharge(ctx context.Context, businessID uuid.UUID, req InitiateChargeReq) httpx.ServiceResult[PaymentView] {
	orderID, err := uuid.Parse(strings.TrimSpace(req.OrderID))
	if err != nil {
		return failFields[PaymentView](CodeValidation, map[string]string{"orderId": "invalid"})
	}
	method := req.Method
	if method != MethodCard && method != MethodTransfer {
		method = MethodCard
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

	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return persist[PaymentView]("select provider", err)
	}

	ref := newPaymentRef()
	// create the pending row first so a provider failure leaves an auditable attempt.
	var created db.Payment
	txErr := s.repo.Tx(ctx, func(tr TxRepository) error {
		p, err := tr.CreatePayment(ctx, db.CreatePaymentParams{
			Ref: ref, BusinessID: businessID, OrderID: pgtype.UUID{Bytes: orderID, Valid: true},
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
		Reference: ref, Amount: money.New(info.TotalMinor, money.Currency(info.Currency)), Email: req.Email,
		Metadata: map[string]string{"orderId": orderID.String(), "paymentId": created.ID.String()},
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

	gross := money.New(info.TotalMinor, money.Currency(info.Currency))
	ref := newPaymentRef()
	var out db.Payment
	txErr := s.repo.Tx(ctx, func(tr TxRepository) error {
		p, err := tr.CreatePayment(ctx, db.CreatePaymentParams{
			Ref: ref, BusinessID: businessID, OrderID: pgtype.UUID{Bytes: orderID, Valid: true},
			Provider: "cash", Method: MethodCash, AmountMinor: info.TotalMinor, Currency: info.Currency,
			Status: StatusSuccessful,
		})
		if err != nil {
			return err
		}
		out = p
		if _, err := ledger.Post(ctx, tr.Tx(), ledger.Spec{
			BusinessID: businessID, Kind: ledger.KindCash, IdempotencyKey: "cash:" + p.ID.String(),
			Memo: "cash payment " + ref, OrderID: &orderID, PaymentID: &p.ID,
			Lines: captureLines(ledger.AccountCash, gross),
		}); err != nil {
			return err
		}
		if err := tr.SetOrderPaymentState(ctx, businessID, orderID, "paid"); err != nil {
			return err
		}
		return s.emitPaid(ctx, tr, info, p)
	})
	if txErr != nil {
		return persist[PaymentView]("record cash", txErr)
	}
	return httpx.Ok(toPaymentView(out), CodeCashRecorded)
}

// ============================ webhook capture ============================

// HandleWebhook verifies the signature, captures the raw body to Mongo, and — on charge.success —
// posts the order_capture ledger entry, flips the payment + order, and emits order.paid, all
// idempotently on the provider ref (RFC §6f). A failed/other event updates state without a post.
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

	switch ev.Kind {
	case "charge.success":
		if err := s.captureSuccess(ctx, pmt, ev); err != nil {
			return persist[struct{}]("capture webhook", err)
		}
	case "charge.failed":
		_ = s.repo.Tx(ctx, func(tr TxRepository) error {
			if _, ok, _ := tr.MarkFailed(ctx, pmt.ID); ok {
				bizID := pmt.BusinessID
				_ = tr.Enqueue(ctx, EventPaymentFailed, &bizID, nil, map[string]string{"paymentId": pmt.ID.String()})
			}
			return nil
		})
	}
	return httpx.Ok(struct{}{}, CodeWebhookAccepted)
}

// captureSuccess runs the idempotent sale capture in one tx. MarkSuccessful only touches a pending
// row, so a duplicate webhook (ok=false) short-circuits with no second ledger post.
func (s *service) captureSuccess(ctx context.Context, pmt db.Payment, ev providers.WebhookEvent) error {
	return s.repo.Tx(ctx, func(tr TxRepository) error {
		providerRef := ev.ProviderID
		marked, ok, err := tr.MarkSuccessful(ctx, pmt.ID, &providerRef, ev.Amount.Amount())
		if err != nil {
			return err
		}
		if !ok {
			return nil // already captured — idempotent
		}
		gross := money.New(marked.AmountMinor, money.Currency(marked.Currency))
		var orderID *uuid.UUID
		if marked.OrderID.Valid {
			oid := uuid.UUID(marked.OrderID.Bytes)
			orderID = &oid
		}
		if _, err := ledger.Post(ctx, tr.Tx(), ledger.Spec{
			BusinessID: marked.BusinessID, Kind: ledger.KindOrderCapture,
			IdempotencyKey: "capture:" + marked.ID.String(), Memo: "capture " + marked.Ref,
			OrderID: orderID, PaymentID: &marked.ID, Lines: captureLines(ledger.AccountReceivable, gross),
		}); err != nil {
			return err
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

// Refund posts a reversal (RFC §6g), calls the provider, and flips the payment to refunded|partial.
func (s *service) Refund(ctx context.Context, businessID uuid.UUID, req RefundReq) httpx.ServiceResult[PaymentView] {
	paymentID, err := uuid.Parse(strings.TrimSpace(req.PaymentID))
	if err != nil {
		return failFields[PaymentView](CodeValidation, map[string]string{"paymentId": "invalid"})
	}
	pmt, found, err := s.repo.GetPayment(ctx, businessID, paymentID)
	if err != nil {
		return persist[PaymentView]("get payment", err)
	}
	if !found {
		return fail[PaymentView](CodePaymentNotFound)
	}
	if pmt.Status != StatusSuccessful && pmt.Status != StatusPartial {
		return fail[PaymentView](CodeNotRefundable)
	}
	amtMinor := pmt.AmountMinor
	if req.AmountMinor != nil {
		amtMinor = *req.AmountMinor
	}
	if amtMinor <= 0 {
		return fail[PaymentView](CodeBadAmount)
	}
	if amtMinor > pmt.AmountMinor {
		return fail[PaymentView](CodeRefundTooMuch)
	}
	cur := money.Currency(pmt.Currency)
	amt := money.New(amtMinor, cur)
	partial := amtMinor < pmt.AmountMinor

	prov, err := s.provider.Payment(ctx)
	if err != nil {
		return persist[PaymentView]("select provider", err)
	}
	pref := ""
	if pmt.ProviderRef != nil {
		pref = *pmt.ProviderRef
	}
	if _, err := prov.Refund(ctx, providers.RefundReq{ProviderRef: pref, Amount: amt}); err != nil {
		return fail[PaymentView](CodeProviderDown)
	}

	var out db.Payment
	txErr := s.repo.Tx(ctx, func(tr TxRepository) error {
		var orderID *uuid.UUID
		if pmt.OrderID.Valid {
			oid := uuid.UUID(pmt.OrderID.Bytes)
			orderID = &oid
		}
		if _, err := ledger.Post(ctx, tr.Tx(), ledger.Spec{
			BusinessID: businessID, Kind: ledger.KindRefund, IdempotencyKey: "refund:" + pmt.ID.String() + ":" + amt.String(),
			Memo: "refund " + pmt.Ref, OrderID: orderID, PaymentID: &pmt.ID,
			Lines: []ledger.Entry{ledger.Debit(ledger.AccountAvailable, amt), ledger.Credit(ledger.AccountReceivable, amt)},
		}); err != nil {
			return err
		}
		status := StatusRefunded
		orderState := "refunded"
		if partial {
			status = StatusPartial
			orderState = "partial"
		}
		if err := tr.SetRefundStatus(ctx, businessID, pmt.ID, status); err != nil {
			return err
		}
		if orderID != nil {
			if err := tr.SetOrderPaymentState(ctx, businessID, *orderID, orderState); err != nil {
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
		return persist[PaymentView]("refund", txErr)
	}
	return httpx.Ok(toPaymentView(out), CodeRefunded)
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

func (s *service) ListForOrder(ctx context.Context, orderID uuid.UUID) httpx.ServiceResult[[]PaymentView] {
	rows, err := s.repo.ListForOrder(ctx, orderID)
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

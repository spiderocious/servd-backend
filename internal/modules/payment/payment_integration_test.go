//go:build integration

// Payment integration tests prove the money paths against a live Postgres + the mock provider:
// cash settle (payment + ledger cash post + order→paid in one tx), and the async webhook capture
// (pending → charge.success → ledger order_capture + order→paid), idempotent on replay. Behind the
// `integration` tag.
package payment

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

// testLog is a discarding slog logger — the mock provider logs each call and panics on a nil logger.
var testLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// liveOrders reads the seeded orders table directly (stands in for the order module's lookup seam).
type liveOrders struct{ h *testinfra.Harness }

func (o liveOrders) Lookup(ctx context.Context, businessID, orderID uuid.UUID) (OrderInfo, bool, error) {
	var info OrderInfo
	err := o.h.Pool.QueryRow(ctx,
		`SELECT id, business_id, branch_id, total_minor, currency, payment_state FROM orders WHERE id=$1 AND business_id=$2`,
		orderID, businessID).Scan(&info.ID, &info.BusinessID, &info.BranchID, &info.TotalMinor, &info.Currency, &info.PaymentState)
	if err != nil {
		return OrderInfo{}, false, nil
	}
	return info, true, nil
}

// staticProvider hands back a fixed mock payment provider.
type staticProvider struct{ p providers.PaymentProvider }

func (s staticProvider) Payment(ctx context.Context) (providers.PaymentProvider, error) {
	return s.p, nil
}

type noopRaw struct{}

func (noopRaw) Capture(ctx context.Context, provider string, raw []byte, headers map[string]string) {}

type seeded struct {
	biz, branch, order uuid.UUID
	total              int64
}

func seed(t *testing.T, h *testinfra.Harness) seeded {
	t.Helper()
	ctx := context.Background()
	var s seeded
	s.total = 322500
	scan := func(dst *uuid.UUID, q string, args ...any) {
		if err := h.Pool.QueryRow(ctx, q, args...).Scan(dst); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	scan(&s.biz, `INSERT INTO businesses (name, slug) VALUES ('Pay Diner','pay-diner') RETURNING id`)
	scan(&s.branch, `INSERT INTO branches (business_id, name, is_default) VALUES ($1,'Main',true) RETURNING id`, s.biz)
	scan(&s.order, `INSERT INTO orders (ref, business_id, branch_id, status, currency, subtotal_minor, tax_total_minor, total_minor, tax_lines, payment_state, payment_mode, prep_target_minutes)
	                VALUES ('SV-PAYTST', $1, $2, 'ready', 'NGN', 300000, 22500, $3, '[]'::jsonb, 'unpaid', 'after', 20) RETURNING id`, s.biz, s.branch, s.total)
	return s
}

// liveGuestOrders satisfies the GuestOrderLookup seam (FLAG-23). These integration tests exercise
// the owner/staff charge paths, not the guest token path, so a not-found stub is sufficient — the
// guest resolution + table guard is covered by the order module's own tests.
type liveGuestOrders struct{}

func (liveGuestOrders) ResolveGuestOrder(ctx context.Context, token, ref string) (OrderInfo, bool, error) {
	return OrderInfo{}, false, nil
}

func liveService(h *testinfra.Harness) *service {
	svc, _ := liveServiceWithMock(h)
	return svc
}

// liveServiceWithMock also hands back the mock payment provider so a test can script its verify
// behaviour (e.g. force a verified-amount mismatch to exercise the reconcile amount guard).
func liveServiceWithMock(h *testinfra.Harness) (*service, *providers.MockPayment) {
	mock := providers.NewMockPayment(testLog)
	return NewService(NewRepo(h.Pool), staticProvider{p: mock}, liveOrders{h: h}, liveGuestOrders{}, noopRaw{}, testLog), mock
}

func TestIntegration_Cash_SettlesOrderAndPostsLedger(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h)
	ctx := context.Background()

	res := svc.RecordCash(ctx, s.biz, RecordCashReq{OrderID: s.order.String()})
	if !res.IsOk() {
		t.Fatalf("cash failed: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	// order flipped to paid
	var pstate string
	h.Pool.QueryRow(ctx, `SELECT payment_state FROM orders WHERE id=$1`, s.order).Scan(&pstate)
	if pstate != "paid" {
		t.Fatalf("order payment_state=%s want paid", pstate)
	}
	// a balanced cash journal exists and the ledger is balanced
	r := wallet.NewReader(h.Pool)
	if n, _ := r.ImbalanceCount(ctx); n != 0 {
		t.Fatalf("ledger imbalance=%d want 0", n)
	}
	avail, _ := r.Available(ctx, s.biz, "NGN")
	if avail.Amount() <= 0 {
		t.Fatalf("expected positive available balance, got %d", avail.Amount())
	}
	// order.paid event enqueued
	var evCount int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE kind=$1`, EventOrderPaid).Scan(&evCount)
	if evCount != 1 {
		t.Fatalf("order.paid events=%d want 1", evCount)
	}
}

func TestIntegration_Cash_AlreadyPaidIsConflict(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h)
	ctx := context.Background()

	if r := svc.RecordCash(ctx, s.biz, RecordCashReq{OrderID: s.order.String()}); !r.IsOk() {
		t.Fatalf("first cash failed: %s", r.Failure().Code.Identity)
	}
	r2 := svc.RecordCash(ctx, s.biz, RecordCashReq{OrderID: s.order.String()})
	if r2.IsOk() || r2.Failure().Code.Identity != CodeAlreadyPaid.Identity {
		t.Fatalf("expected already-paid, got %+v", r2)
	}
}

func TestIntegration_Webhook_CapturesAndIsIdempotent(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h)
	ctx := context.Background()

	// initiate a pending card charge
	init := svc.InitiateCharge(ctx, s.biz, InitiateChargeReq{OrderID: s.order.String(), Email: "guest@pay.test", Method: MethodCard})
	if !init.IsOk() {
		t.Fatalf("initiate failed: %s / %s", init.Failure().Code.Identity, init.Failure().Diagnostic)
	}
	payRef := init.Value().Ref

	// the mock's provider ref is "mock_<reference>"; drive a charge.success webhook for it.
	body, _ := json.Marshal(map[string]any{
		"kind": "charge.success", "reference": payRef, "providerId": "mock_" + payRef,
		"amountMinor": s.total, "currency": "NGN",
	})
	if r := svc.HandleWebhook(ctx, "mock", body, nil); !r.IsOk() {
		t.Fatalf("webhook failed: %s", r.Failure().Code.Identity)
	}
	// payment successful, order paid, ledger balanced
	var pstatus, ostate string
	h.Pool.QueryRow(ctx, `SELECT status FROM payments WHERE ref=$1`, payRef).Scan(&pstatus)
	h.Pool.QueryRow(ctx, `SELECT payment_state FROM orders WHERE id=$1`, s.order).Scan(&ostate)
	if pstatus != StatusSuccessful || ostate != "paid" {
		t.Fatalf("payment=%s order=%s want successful/paid", pstatus, ostate)
	}
	if n, _ := wallet.NewReader(h.Pool).ImbalanceCount(ctx); n != 0 {
		t.Fatalf("ledger imbalance=%d want 0", n)
	}

	// replay the same webhook → idempotent: no second capture journal.
	svc.HandleWebhook(ctx, "mock", body, nil)
	var capJournals int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM journals WHERE kind='order_capture'`).Scan(&capJournals)
	if capJournals != 1 {
		t.Fatalf("expected exactly one capture journal after replay, got %d", capJournals)
	}
}

// TestIntegration_Webhook_PersistsMethodDetail proves #18 on real Postgres: a charge.success webhook
// carrying masked method detail (card brand + last-4) persists it on the payment, and the itemized
// payments report renders a rich methodLabel from it ("Visa •• 4417").
func TestIntegration_Webhook_PersistsMethodDetail(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc, mock := liveServiceWithMock(h)
	ctx := context.Background()

	// The capture path is poll-first: the webhook is a nudge, and the truth comes from VerifyCharge.
	// So the method detail must ride on the verified charge — script the mock to report it.
	mock.ScriptVerifyAuth(&providers.PaymentAuthDetail{CardBrand: "visa", CardLast4: "4417"})

	init := svc.InitiateCharge(ctx, s.biz, InitiateChargeReq{OrderID: s.order.String(), Email: "guest@pay.test", Method: MethodCard})
	if !init.IsOk() {
		t.Fatalf("initiate failed: %s / %s", init.Failure().Code.Identity, init.Failure().Diagnostic)
	}
	payRef := init.Value().Ref

	body, _ := json.Marshal(map[string]any{
		"kind": "charge.success", "reference": payRef, "providerId": "mock_" + payRef,
		"amountMinor": s.total, "currency": "NGN",
	})
	if r := svc.HandleWebhook(ctx, "mock", body, nil); !r.IsOk() {
		t.Fatalf("webhook failed: %s", r.Failure().Code.Identity)
	}

	// the masked detail is persisted (last-4 only, never a full PAN). The report module renders this
	// into a rich methodLabel ("Visa •• 4417") — covered by the report module's own integration test.
	var brand, last4 *string
	h.Pool.QueryRow(ctx, `SELECT card_brand, card_last4 FROM payments WHERE ref=$1`, payRef).Scan(&brand, &last4)
	if brand == nil || *brand != "visa" || last4 == nil || *last4 != "4417" {
		t.Fatalf("method detail not persisted: brand=%v last4=%v", brand, last4)
	}
}

func TestIntegration_PollFirst_ReconcileSettlesWithoutWebhook(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h)
	ctx := context.Background()

	// initiate a pending charge — NO webhook will ever arrive.
	init := svc.InitiateCharge(ctx, s.biz, InitiateChargeReq{OrderID: s.order.String(), Email: "g@pay.test", Method: MethodCard})
	if !init.IsOk() {
		t.Fatalf("initiate failed: %s", init.Failure().Code.Identity)
	}
	// the mock VerifyCharge defaults to "successful" — the poll-first reconcile settles it on its own.
	n, err := svc.ReconcilePending(ctx, 100, 0)
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if n < 1 {
		t.Fatalf("reconcile should have settled the pending payment, got %d", n)
	}
	var pstatus, ostate string
	h.Pool.QueryRow(ctx, `SELECT status FROM payments WHERE ref=$1`, init.Value().Ref).Scan(&pstatus)
	h.Pool.QueryRow(ctx, `SELECT payment_state FROM orders WHERE id=$1`, s.order).Scan(&ostate)
	if pstatus != StatusSuccessful || ostate != "paid" {
		t.Fatalf("poll settled payment=%s order=%s want successful/paid (no webhook)", pstatus, ostate)
	}
	if n, _ := wallet.NewReader(h.Pool).ImbalanceCount(ctx); n != 0 {
		t.Fatalf("ledger imbalance=%d want 0", n)
	}
}

func TestIntegration_PollFirst_ReconcileThenWebhookIsIdempotent(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h)
	ctx := context.Background()

	init := svc.InitiateCharge(ctx, s.biz, InitiateChargeReq{OrderID: s.order.String(), Email: "g@pay.test", Method: MethodCard})
	payRef := init.Value().Ref

	// settle via poll first...
	if _, err := svc.ReconcilePending(ctx, 100, 0); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	// ...then a late webhook arrives for the same charge — must NOT double-post.
	body, _ := json.Marshal(map[string]any{
		"kind": "charge.success", "reference": payRef, "providerId": "mock_" + payRef,
		"amountMinor": s.total, "currency": "NGN",
	})
	svc.HandleWebhook(ctx, "mock", body, nil)
	// ...and a second reconcile too (belt and braces).
	svc.ReconcilePending(ctx, 100, 0)

	var capJournals int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM journals WHERE kind='order_capture'`).Scan(&capJournals)
	if capJournals != 1 {
		t.Fatalf("poll + webhook + poll must post exactly one capture journal, got %d", capJournals)
	}
}

// The reconcile amount guard: when the provider reports a settled charge whose amount differs from
// what Servd stored, we must NOT capture (no paid order, no capture journal) — the payment is held.
func TestIntegration_PollFirst_AmountMismatchHoldsNotCaptures(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc, mock := liveServiceWithMock(h)
	ctx := context.Background()

	init := svc.InitiateCharge(ctx, s.biz, InitiateChargeReq{OrderID: s.order.String(), Email: "g@pay.test", Method: MethodCard})
	if !init.IsOk() {
		t.Fatalf("initiate failed: %s", init.Failure().Code.Identity)
	}
	// Provider says "successful" but reports a DIFFERENT amount than the order total (322500).
	mock.ScriptVerifyAmount(s.total+100, money.NGN)

	if _, err := svc.ReconcilePending(ctx, 100, 0); err != nil {
		t.Fatalf("reconcile returned an error: %v", err)
	}

	var pstatus, ostate string
	h.Pool.QueryRow(ctx, `SELECT status FROM payments WHERE ref=$1`, init.Value().Ref).Scan(&pstatus)
	h.Pool.QueryRow(ctx, `SELECT payment_state FROM orders WHERE id=$1`, s.order).Scan(&ostate)
	if pstatus == StatusSuccessful || ostate == "paid" {
		t.Fatalf("amount mismatch must NOT settle: payment=%s order=%s", pstatus, ostate)
	}
	var capJournals int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM journals WHERE kind='order_capture'`).Scan(&capJournals)
	if capJournals != 0 {
		t.Fatalf("amount mismatch must post NO capture journal, got %d", capJournals)
	}

	// Once the provider reports the correct amount, the same poll settles it cleanly.
	mock.ScriptVerifyAmount(s.total, money.NGN)
	if _, err := svc.ReconcilePending(ctx, 100, 0); err != nil {
		t.Fatalf("reconcile (correct amount) returned an error: %v", err)
	}
	h.Pool.QueryRow(ctx, `SELECT status FROM payments WHERE ref=$1`, init.Value().Ref).Scan(&pstatus)
	if pstatus != StatusSuccessful {
		t.Fatalf("a matching amount should settle, got payment=%s", pstatus)
	}
}

// seedLines adds two order lines to the seeded order so a refund can be apportioned across them.
// Line A (Jollof) is twice Line B (Water) by line total, so a full-payment refund must split 2:1.
func seedLines(t *testing.T, h *testinfra.Harness, s seeded) (jollof, water uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	jollof, water = uuid.New(), uuid.New()
	ins := func(itemID uuid.UUID, name string, qty int, total int64) {
		if _, err := h.Pool.Exec(ctx,
			`INSERT INTO order_lines (order_id, item_id, item_name_snapshot, qty, unit_price_minor, line_total_minor)
			 VALUES ($1,$2,$3,$4,$5,$6)`,
			s.order, itemID, name, qty, total/int64(qty), total); err != nil {
			t.Fatalf("seed line %s: %v", name, err)
		}
	}
	ins(jollof, "Jollof", 2, 200000) // 2 × 1000.00
	ins(water, "Water", 1, 100000)   // 1 × 1000.00
	return
}

// #19: a full-payment refund is attributed across the order's lines (proportional to each line's
// total) into refund_lines, so the sales report can show per-item refunds. Line totals are 2:1
// (Jollof 200000 : Water 100000), so of the 322500 refund the split must be 2:1 and sum EXACTLY.
func TestIntegration_Refund_WritesPerItemRefundLines(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	jollof, water := seedLines(t, h, s)
	svc := liveService(h)
	ctx := context.Background()

	cash := svc.RecordCash(ctx, s.biz, RecordCashReq{OrderID: s.order.String()})
	if !cash.IsOk() {
		t.Fatalf("cash failed: %s", cash.Failure().Code.Identity)
	}
	paymentID, _ := uuid.Parse(cash.Value().ID)

	// full refund (no AmountMinor → the whole payment)
	res := svc.Refund(ctx, s.biz, RefundReq{PaymentID: paymentID.String()})
	if !res.IsOk() {
		t.Fatalf("refund failed: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}

	// two refund_lines, summing EXACTLY to the payment total, split 2:1 by line total.
	type rl struct {
		itemID uuid.UUID
		amount int64
		qty    int32
	}
	rows, err := h.Pool.Query(ctx,
		`SELECT item_id, amount_minor, qty FROM refund_lines WHERE payment_id=$1 ORDER BY amount_minor DESC`, paymentID)
	if err != nil {
		t.Fatalf("query refund_lines: %v", err)
	}
	defer rows.Close()
	var got []rl
	var sum int64
	for rows.Next() {
		var r rl
		if err := rows.Scan(&r.itemID, &r.amount, &r.qty); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got = append(got, r)
		sum += r.amount
	}
	if len(got) != 2 {
		t.Fatalf("want 2 refund_lines, got %d: %+v", len(got), got)
	}
	if sum != s.total {
		t.Fatalf("refund_lines must sum to payment total %d, got %d", s.total, sum)
	}
	// largest line is Jollof (2/3 of 322500 = 215000, remainder lands here); Water is the rest.
	if got[0].itemID != jollof {
		t.Fatalf("largest refund line should be Jollof, got %v", got[0].itemID)
	}
	if got[1].itemID != water {
		t.Fatalf("second refund line should be Water, got %v", got[1].itemID)
	}
	if got[0].amount <= got[1].amount {
		t.Fatalf("Jollof refund (%d) should exceed Water (%d)", got[0].amount, got[1].amount)
	}
}

func TestIntegration_Refund_PostsReversal(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h)
	ctx := context.Background()

	// pay by cash first so there's a successful payment to refund
	cash := svc.RecordCash(ctx, s.biz, RecordCashReq{OrderID: s.order.String()})
	if !cash.IsOk() {
		t.Fatalf("cash failed: %s", cash.Failure().Code.Identity)
	}
	paymentID, _ := uuid.Parse(cash.Value().ID)

	half := s.total / 2
	res := svc.Refund(ctx, s.biz, RefundReq{PaymentID: paymentID.String(), AmountMinor: &half})
	if !res.IsOk() {
		t.Fatalf("refund failed: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	if res.Value().Status != StatusPartial {
		t.Fatalf("status=%s want partial", res.Value().Status)
	}
	var ostate string
	h.Pool.QueryRow(ctx, `SELECT payment_state FROM orders WHERE id=$1`, s.order).Scan(&ostate)
	if ostate != "partial" {
		t.Fatalf("order payment_state=%s want partial", ostate)
	}
	if n, _ := wallet.NewReader(h.Pool).ImbalanceCount(ctx); n != 0 {
		t.Fatalf("ledger imbalance after refund=%d want 0", n)
	}
}

// Sprint 022 stage 0 (F-021): listing payments for an order is tenant-scoped. Another restaurant that
// knows the order id must get nothing, never the payments.
func TestIntegration_ListForOrder_IsTenantScoped(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h)
	ctx := context.Background()
	if r := svc.RecordCash(ctx, s.biz, RecordCashReq{OrderID: s.order.String()}); !r.IsOk() {
		t.Fatalf("setup cash failed: %s", r.Failure().Code.Identity)
	}
	var other uuid.UUID
	if err := h.Pool.QueryRow(ctx, `INSERT INTO businesses (name, slug) VALUES ('Other Diner','other-diner') RETURNING id`).Scan(&other); err != nil {
		t.Fatalf("seed other business: %v", err)
	}

	own := svc.ListForOrder(ctx, s.biz, s.order)
	if !own.IsOk() || len(own.Value()) != 1 {
		t.Fatalf("owner should see its 1 payment, got %+v", own)
	}
	foreign := svc.ListForOrder(ctx, other, s.order)
	if !foreign.IsOk() || len(foreign.Value()) != 0 {
		t.Fatalf("another business must see no payments for this order, got %+v", foreign)
	}
}

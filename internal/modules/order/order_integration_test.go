//go:build integration

// Order integration tests exercise the real place-order path against a live Postgres: the order
// service wired to its real repo, the real menu service as the Pricer, and the real tax service as
// the Taxer — the exact adapters the composition root builds. They prove the one transaction
// writes the order + snapshotted lines + ticket + per-line state + the outbox event, that the money
// math is integer-exact, and that the lifecycle + auto-advance update real rows. Behind the
// `integration` tag; run with: go test -tags=integration ./internal/modules/order/...
package order

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"servd/backend/internal/modules/menu"
	"servd/backend/internal/modules/tax"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

// liveTokens resolves a fixed scope (the test seeds the matching table_token, but the order service
// only needs the scope; the menu Pricer reads items by the real business/branch).
type liveTokens struct{ scope GuestScope }

func (t liveTokens) Resolve(_ context.Context, _ string) (GuestScope, bool) { return t.scope, true }

// menuPricer adapts the real menu.Service to order.Pricer (same shape as server.go's orderPricer).
type menuPricer struct{ svc menu.Service }

func (p menuPricer) Price(ctx context.Context, biz uuid.UUID, branch *uuid.UUID, table *uuid.UUID, item uuid.UUID, variation *uuid.UUID, sides []uuid.UUID) (PricedLine, error) {
	r, err := p.svc.PriceLine(ctx, biz, branch, menu.PriceLineReq{ItemID: item, VariationID: variation, SideIDs: sides})
	if err != nil {
		return PricedLine{}, err
	}
	return PricedLine{ItemName: r.ItemName, VariationLabel: r.VariationLabel, SideLabels: r.SideLabels, UnitPriceMinor: r.UnitPriceMinor, Available: r.Available, Reason: r.Reason}, nil
}

// taxCompute adapts the real tax.Service to order.Taxer (same shape as server.go's orderTaxer).
type taxCompute struct{ svc tax.Service }

func (t taxCompute) Compute(ctx context.Context, biz uuid.UUID, branch *uuid.UUID, subtotalMinor int64, currency string, orderType string) (TaxResult, error) {
	comp, err := t.svc.ComputeForOrder(ctx, biz, branch, money.New(subtotalMinor, money.Currency(currency)), tax.OrderType(orderType))
	if err != nil {
		return TaxResult{}, err
	}
	raw, _ := json.Marshal(comp.Lines)
	return TaxResult{TaxTotalMinor: comp.TaxTotal.Amount(), RawLines: string(raw)}, nil
}

// seeded holds the ids a test needs to act.
type seeded struct {
	biz, branch, table, item uuid.UUID
}

// seedMenu plants a business + branch + table + live menu group with one visible category and one
// priced, available item, plus a 7.5% on_top VAT rule. Returns the ids.
func seedMenu(t *testing.T, h *testinfra.Harness) seeded {
	t.Helper()
	ctx := context.Background()
	var s seeded
	exec := func(q string, args ...any) {
		if _, err := h.Pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed exec: %v\n%s", err, q)
		}
	}
	scan := func(dst *uuid.UUID, q string, args ...any) {
		if err := h.Pool.QueryRow(ctx, q, args...).Scan(dst); err != nil {
			t.Fatalf("seed scan: %v\n%s", err, q)
		}
	}
	scan(&s.biz, `INSERT INTO businesses (name, slug, type, currency) VALUES ('Int Diner','int-diner','restaurant','NGN') RETURNING id`)
	scan(&s.branch, `INSERT INTO branches (business_id, name, is_default) VALUES ($1,'Main',true) RETURNING id`, s.biz)
	scan(&s.table, `INSERT INTO tables (business_id, branch_id, label, seats) VALUES ($1,$2,'T1',4) RETURNING id`, s.biz, s.branch)
	exec(`INSERT INTO table_tokens (token, table_id, branch_id, business_id, active) VALUES ('QR-INT',$1,$2,$3,true)`, s.table, s.branch, s.biz)

	var groupID, catID uuid.UUID
	scan(&groupID, `INSERT INTO menu_groups (business_id, branch_id, name, live) VALUES ($1,$2,'All day',true) RETURNING id`, s.biz, s.branch)
	scan(&catID, `INSERT INTO categories (menu_group_id, business_id, name, visible) VALUES ($1,$2,'Mains',true) RETURNING id`, groupID, s.biz)
	scan(&s.item, `INSERT INTO items (menu_group_id, category_id, business_id, name, status, base_price_minor) VALUES ($1,$2,$3,'Jollof Rice','available',150000) RETURNING id`, groupID, catID, s.biz)

	// 7.5% VAT, on_top, applies to all.
	exec(`INSERT INTO tax_rules (business_id, branch_id, name, rate_bps, calc, type, applies_to, active, show_on_receipt)
	       VALUES ($1, NULL, 'VAT', 750, 'percent', 'on_top', 'all', true, true)`, s.biz)
	return s
}

func liveOrderService(t *testing.T, h *testinfra.Harness, s seeded) *service {
	t.Helper()
	menuSvc := menu.NewService(menu.NewRepo(h.Pool), nil, nil, "NGN")
	taxSvc := tax.NewService(tax.NewRepo(h.Pool), "NGN")
	scope := GuestScope{BusinessID: s.biz, BranchID: s.branch, TableID: s.table}
	return NewService(NewRepo(h.Pool), menuPricer{svc: menuSvc}, taxCompute{svc: taxSvc}, liveTokens{scope: scope}, "NGN", nil)
}

func TestIntegration_PlaceOrder_RealTx_WritesEverything(t *testing.T) {
	h := testinfra.New(t)
	s := seedMenu(t, h)
	svc := liveOrderService(t, h, s)
	ctx := context.Background()

	res := svc.PlaceOrder(ctx, "QR-INT", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: s.item.String(), Qty: 2}}})
	if !res.IsOk() {
		t.Fatalf("place failed: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	v := res.Value()
	// 2 × ₦1500 = 300000; VAT 7.5% = 22500; total 322500.
	if v.Subtotal.Amount() != 300000 || v.TaxTotal.Amount() != 22500 || v.Total.Amount() != 322500 {
		t.Fatalf("money wrong: subtotal=%d tax=%d total=%d", v.Subtotal.Amount(), v.TaxTotal.Amount(), v.Total.Amount())
	}

	// order row exists and is incoming
	var status string
	if err := h.Pool.QueryRow(ctx, `SELECT status FROM orders WHERE ref=$1`, v.Ref).Scan(&status); err != nil {
		t.Fatalf("order row missing: %v", err)
	}
	if status != StatusIncoming {
		t.Fatalf("status=%s want incoming", status)
	}
	// one order line, snapshotted
	var lineCount int
	var nameSnap string
	h.Pool.QueryRow(ctx, `SELECT count(*), max(item_name_snapshot) FROM order_lines WHERE order_id=(SELECT id FROM orders WHERE ref=$1)`, v.Ref).Scan(&lineCount, &nameSnap)
	if lineCount != 1 || nameSnap != "Jollof Rice" {
		t.Fatalf("lines=%d name=%q", lineCount, nameSnap)
	}
	// one ticket + one line-state row
	var ticketCount, stateCount int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM tickets WHERE order_id=(SELECT id FROM orders WHERE ref=$1)`, v.Ref).Scan(&ticketCount)
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM ticket_line_states tls JOIN tickets tk ON tk.id=tls.ticket_id WHERE tk.order_id=(SELECT id FROM orders WHERE ref=$1)`, v.Ref).Scan(&stateCount)
	if ticketCount != 1 || stateCount != 1 {
		t.Fatalf("ticket=%d state=%d want 1/1", ticketCount, stateCount)
	}
	// outbox has an order.created event
	var evCount int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE kind=$1`, EventOrderCreated).Scan(&evCount)
	if evCount != 1 {
		t.Fatalf("outbox order.created=%d want 1", evCount)
	}
}

func TestIntegration_SoldOutItem_FailsCleanly_NoRowsWritten(t *testing.T) {
	h := testinfra.New(t)
	s := seedMenu(t, h)
	// 86 the item.
	if _, err := h.Pool.Exec(context.Background(),
		`INSERT INTO availability_states (business_id, branch_id, target_kind, target_id, state) VALUES ($1,$2,'item',$3,'sold_out')`,
		s.biz, s.branch, s.item); err != nil {
		t.Fatalf("seed 86: %v", err)
	}
	svc := liveOrderService(t, h, s)
	ctx := context.Background()

	res := svc.PlaceOrder(ctx, "QR-INT", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: s.item.String(), Qty: 1}}})
	if res.IsOk() {
		t.Fatalf("expected conflict, got ok")
	}
	if res.Failure().Code.Identity != CodeItemUnavailable.Identity {
		t.Fatalf("code=%s want %s", res.Failure().Code.Identity, CodeItemUnavailable.Identity)
	}
	// nothing written
	var orderCount int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM orders`).Scan(&orderCount)
	if orderCount != 0 {
		t.Fatalf("expected no orders written, got %d", orderCount)
	}
}

func TestIntegration_KitchenFlow_CascadesOrderToReady(t *testing.T) {
	h := testinfra.New(t)
	s := seedMenu(t, h)
	svc := liveOrderService(t, h, s)
	ctx := context.Background()

	placed := svc.PlaceOrder(ctx, "QR-INT", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: s.item.String(), Qty: 1}}})
	if !placed.IsOk() {
		t.Fatalf("place: %s", placed.Failure().Code.Identity)
	}
	var orderID, ticketID uuid.UUID
	h.Pool.QueryRow(ctx, `SELECT id FROM orders WHERE ref=$1`, placed.Value().Ref).Scan(&orderID)
	h.Pool.QueryRow(ctx, `SELECT id FROM tickets WHERE order_id=$1`, orderID).Scan(&ticketID)

	if r := svc.StartTicket(ctx, s.biz, ticketID); !r.IsOk() {
		t.Fatalf("start: %s", r.Failure().Code.Identity)
	}
	if r := svc.ReadyTicket(ctx, s.biz, ticketID); !r.IsOk() {
		t.Fatalf("ready: %s", r.Failure().Code.Identity)
	}
	var status string
	h.Pool.QueryRow(ctx, `SELECT status FROM orders WHERE id=$1`, orderID).Scan(&status)
	if status != StatusReady {
		t.Fatalf("order status=%s want ready", status)
	}
	// then serve
	if r := svc.ServeOrder(ctx, s.biz, orderID); !r.IsOk() {
		t.Fatalf("serve: %s", r.Failure().Code.Identity)
	}
	h.Pool.QueryRow(ctx, `SELECT status FROM orders WHERE id=$1`, orderID).Scan(&status)
	if status != StatusServed {
		t.Fatalf("order status=%s want served", status)
	}
}

func TestIntegration_AutoAdvance_FlipsIncomingToPreparing(t *testing.T) {
	h := testinfra.New(t)
	s := seedMenu(t, h)
	svc := liveOrderService(t, h, s)
	ctx := context.Background()

	placed := svc.PlaceOrder(ctx, "QR-INT", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: s.item.String(), Qty: 1}}})
	var orderID uuid.UUID
	h.Pool.QueryRow(ctx, `SELECT id FROM orders WHERE ref=$1`, placed.Value().Ref).Scan(&orderID)
	// backdate placed_at so it's past the 30s window.
	h.Pool.Exec(ctx, `UPDATE orders SET placed_at = now() - interval '1 minute' WHERE id=$1`, orderID)

	n, err := svc.AutoAdvanceDue(ctx)
	if err != nil || n != 1 {
		t.Fatalf("auto-advance n=%d err=%v want 1", n, err)
	}
	var status string
	h.Pool.QueryRow(ctx, `SELECT status FROM orders WHERE id=$1`, orderID).Scan(&status)
	if status != StatusPreparing {
		t.Fatalf("status=%s want preparing", status)
	}
	// a status_changed event with reason auto landed in the outbox.
	var evCount int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE kind=$1`, EventOrderStatusChanged).Scan(&evCount)
	if evCount < 1 {
		t.Fatalf("expected a status_changed event, got %d", evCount)
	}
}

func TestIntegration_TableSession_GroupsOrders(t *testing.T) {
	h := testinfra.New(t)
	s := seedMenu(t, h)
	svc := liveOrderService(t, h, s)
	ctx := context.Background()

	opened := svc.OpenSession(ctx, s.biz, s.branch, OpenSessionReq{TableID: s.table.String()})
	if !opened.IsOk() {
		t.Fatalf("open: %s", opened.Failure().Code.Identity)
	}
	// an order placed now attaches to the open session.
	placed := svc.PlaceOrder(ctx, "QR-INT", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: s.item.String(), Qty: 1}}})
	if !placed.IsOk() {
		t.Fatalf("place: %s", placed.Failure().Code.Identity)
	}
	var sessionID uuid.UUID
	var attached bool
	h.Pool.QueryRow(ctx, `SELECT session_id IS NOT NULL FROM orders WHERE ref=$1`, placed.Value().Ref).Scan(&attached)
	if !attached {
		t.Fatalf("order not attached to open session")
	}
	sid, _ := uuid.Parse(opened.Value().ID)
	sessionID = sid
	if r := svc.CloseSession(ctx, s.biz, sessionID); !r.IsOk() {
		t.Fatalf("close: %s", r.Failure().Code.Identity)
	}
}

// TestIntegration_ArchiveOrders_KeysetAcrossBranches proves the FLAG-17 owner sales archive against
// real SQL: cross-branch, newest-first, keyset pagination with no duplicates or gaps across pages.
func TestIntegration_ArchiveOrders_KeysetAcrossBranches(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	s := seedMenu(t, h)

	// a second branch under the same business
	var branch2 uuid.UUID
	if err := h.Pool.QueryRow(ctx,
		`INSERT INTO branches (business_id, name) VALUES ($1,'Second') RETURNING id`, s.biz).Scan(&branch2); err != nil {
		t.Fatalf("seed branch2: %v", err)
	}
	base := time.Now().UTC().Add(-50 * time.Hour)
	seedArchiveRow := func(ref string, branch uuid.UUID, placed time.Time) {
		if _, err := h.Pool.Exec(ctx,
			`INSERT INTO orders (ref, business_id, branch_id, status, payment_state, total_minor, placed_at)
			 VALUES ($1,$2,$3,'served','paid',100000,$4)`, ref, s.biz, branch, placed); err != nil {
			t.Fatalf("seed order %s: %v", ref, err)
		}
	}
	// interleave branches in time
	for i, b := range []uuid.UUID{s.branch, branch2, s.branch, branch2, s.branch, branch2} {
		seedArchiveRow(fmt.Sprintf("AR-%d", i+1), b, base.Add(time.Duration(i+1)*time.Hour))
	}

	svc := liveOrderService(t, h, s)
	var seen []string
	cursor := ""
	for page := 0; page < 10; page++ { // safety bound
		r := svc.ArchiveOrders(ctx, s.biz, nil, "", nil, nil, cursor, 2)
		if !r.IsOk() {
			t.Fatalf("archive page %d failed: %s", page, r.Failure().Code.Identity)
		}
		for _, o := range r.Value().Orders {
			seen = append(seen, o.Ref)
		}
		cursor = r.Value().NextCursor
		if cursor == "" {
			break
		}
	}
	// all 6, newest-first (AR-6 placed latest), no dupes
	want := []string{"AR-6", "AR-5", "AR-4", "AR-3", "AR-2", "AR-1"}
	if len(seen) != len(want) {
		t.Fatalf("archive should page through all %d orders, got %d: %v", len(want), len(seen), seen)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("archive order wrong at %d: got %q want %q (full %v)", i, seen[i], want[i], seen)
		}
	}
}

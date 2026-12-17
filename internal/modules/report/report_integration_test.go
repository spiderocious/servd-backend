//go:build integration

// Report integration tests prove the aggregation SQL against a live Postgres: the order summary
// sums only what it should (and counts paid vs voided), the payment mix excludes non-successful
// payments, and the waiter-call metrics compute response time + the 120s SLA correctly. These are
// the real value here — the roll-up queries themselves — so they run against seeded rows, not fakes.
// Behind the `integration` tag.
package report

import (
	"context"
	"testing"
	"time"

	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

func seedBusinessBranch(t *testing.T, h *testinfra.Harness) (uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	var biz, branch uuid.UUID
	if err := h.Pool.QueryRow(ctx,
		`INSERT INTO businesses (name, slug) VALUES ('Report Diner','report-diner') RETURNING id`).Scan(&biz); err != nil {
		t.Fatalf("seed business: %v", err)
	}
	if err := h.Pool.QueryRow(ctx,
		`INSERT INTO branches (business_id, name, is_default) VALUES ($1,'Main',true) RETURNING id`, biz).Scan(&branch); err != nil {
		t.Fatalf("seed branch: %v", err)
	}
	return biz, branch
}

func seedOrder(t *testing.T, h *testinfra.Harness, biz, branch uuid.UUID, ref, status, payState string, total, tax, svc, disc int64, placed time.Time) {
	t.Helper()
	_, err := h.Pool.Exec(context.Background(),
		`INSERT INTO orders (ref, business_id, branch_id, status, payment_state,
		   subtotal_minor, discount_minor, service_charge_minor, tax_total_minor, total_minor, placed_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		ref, biz, branch, status, payState, total, disc, svc, tax, total, placed)
	if err != nil {
		t.Fatalf("seed order %s: %v", ref, err)
	}
}

func seedPayment(t *testing.T, h *testinfra.Harness, biz uuid.UUID, ref, method, status string, amount, fee int64, created time.Time) {
	t.Helper()
	_, err := h.Pool.Exec(context.Background(),
		`INSERT INTO payments (ref, business_id, provider, method, amount_minor, fee_minor, status, created_at)
		 VALUES ($1,$2,'mock',$3,$4,$5,$6,$7)`,
		ref, biz, method, amount, fee, status, created)
	if err != nil {
		t.Fatalf("seed payment %s: %v", ref, err)
	}
}

func seedCall(t *testing.T, h *testinfra.Harness, biz, branch uuid.UUID, status string, created time.Time, accepted *time.Time) {
	t.Helper()
	_, err := h.Pool.Exec(context.Background(),
		`INSERT INTO calls (business_id, branch_id, status, created_at, accepted_at)
		 VALUES ($1,$2,$3,$4,$5)`, biz, branch, status, created, accepted)
	if err != nil {
		t.Fatalf("seed call: %v", err)
	}
}

func liveService(h *testinfra.Harness) *service {
	return NewService(NewRepo(h.Pool), "NGN")
}

func window() Range {
	return Range{From: time.Now().Add(-48 * time.Hour), To: time.Now().Add(time.Hour)}
}

func TestIntegration_OrderSummary_SumsAndCounts(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, branch := seedBusinessBranch(t, h)
	now := time.Now().Add(-1 * time.Hour)
	// two paid, one voided (voided excluded from paid_gross), one unpaid
	seedOrder(t, h, biz, branch, "O-1", "served", "paid", 100000, 7500, 5000, 0, now)
	seedOrder(t, h, biz, branch, "O-2", "served", "paid", 50000, 3750, 2500, 1000, now)
	seedOrder(t, h, biz, branch, "O-3", "voided", "unpaid", 20000, 0, 0, 0, now)
	seedOrder(t, h, biz, branch, "O-4", "incoming", "unpaid", 30000, 0, 0, 0, now)

	r := liveService(h).Summary(ctx, biz, nil, window())
	if !r.IsOk() {
		t.Fatalf("summary failed: %v", r.Failure().Code.Identity)
	}
	v := r.Value()
	if v.Orders != 4 {
		t.Fatalf("orders: want 4, got %d", v.Orders)
	}
	if v.PaidOrders != 2 {
		t.Fatalf("paid orders: want 2, got %d", v.PaidOrders)
	}
	if v.VoidedOrders != 1 {
		t.Fatalf("voided orders: want 1, got %d", v.VoidedOrders)
	}
	if v.Gross.Amount() != 200000 { // 100000+50000+20000+30000
		t.Fatalf("gross: want 200000, got %d", v.Gross.Amount())
	}
	if v.PaidGross.Amount() != 150000 { // only the 2 paid
		t.Fatalf("paid gross: want 150000, got %d", v.PaidGross.Amount())
	}
	if v.Tax.Amount() != 11250 {
		t.Fatalf("tax: want 11250, got %d", v.Tax.Amount())
	}
}

func TestIntegration_OrderSummary_BranchFilter(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, branch := seedBusinessBranch(t, h)
	// a second branch whose orders must NOT be counted
	var branch2 uuid.UUID
	if err := h.Pool.QueryRow(ctx,
		`INSERT INTO branches (business_id, name) VALUES ($1,'Second') RETURNING id`, biz).Scan(&branch2); err != nil {
		t.Fatalf("seed branch2: %v", err)
	}
	now := time.Now().Add(-1 * time.Hour)
	seedOrder(t, h, biz, branch, "B1-1", "served", "paid", 10000, 0, 0, 0, now)
	seedOrder(t, h, biz, branch2, "B2-1", "served", "paid", 99999, 0, 0, 0, now)

	r := liveService(h).Summary(ctx, biz, &branch, window())
	if !r.IsOk() {
		t.Fatalf("summary failed")
	}
	if r.Value().Orders != 1 || r.Value().Gross.Amount() != 10000 {
		t.Fatalf("branch filter leaked: orders=%d gross=%d", r.Value().Orders, r.Value().Gross.Amount())
	}
}

func TestIntegration_PaymentsByMethod_ExcludesNonSuccessful(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, _ := seedBusinessBranch(t, h)
	now := time.Now().Add(-1 * time.Hour)
	seedPayment(t, h, biz, "P-1", "card", "successful", 60000, 900, now)
	seedPayment(t, h, biz, "P-2", "card", "successful", 40000, 600, now)
	seedPayment(t, h, biz, "P-3", "cash", "successful", 30000, 0, now)
	seedPayment(t, h, biz, "P-4", "card", "failed", 99999, 0, now)   // excluded
	seedPayment(t, h, biz, "P-5", "transfer", "pending", 88888, 0, now) // excluded

	r := liveService(h).Payments(ctx, biz, window())
	if !r.IsOk() {
		t.Fatalf("payments failed: %v", r.Failure().Code.Identity)
	}
	slices := r.Value()
	byMethod := map[string]PaymentSlice{}
	for _, s := range slices {
		byMethod[s.Method] = s
	}
	if len(slices) != 2 {
		t.Fatalf("want card+cash only (2 methods), got %d: %+v", len(slices), slices)
	}
	if byMethod["card"].Payments != 2 || byMethod["card"].Amount.Amount() != 100000 || byMethod["card"].Fee.Amount() != 1500 {
		t.Fatalf("card slice wrong: %+v", byMethod["card"])
	}
	if byMethod["cash"].Payments != 1 || byMethod["cash"].Amount.Amount() != 30000 {
		t.Fatalf("cash slice wrong: %+v", byMethod["cash"])
	}
}

func TestIntegration_WaiterCalls_ResponseAndSLA(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, branch := seedBusinessBranch(t, h)
	base := time.Now().Add(-1 * time.Hour)
	// done, accepted at +60s (within SLA)
	acc1 := base.Add(60 * time.Second)
	seedCall(t, h, biz, branch, "done", base, &acc1)
	// done, accepted at +180s (over the 120s SLA)
	acc2 := base.Add(180 * time.Second)
	seedCall(t, h, biz, branch, "done", base, &acc2)
	// cancelled, never accepted
	seedCall(t, h, biz, branch, "cancelled", base, nil)

	r := liveService(h).WaiterCalls(ctx, biz, nil, window())
	if !r.IsOk() {
		t.Fatalf("waiter calls failed: %v", r.Failure().Code.Identity)
	}
	v := r.Value()
	if v.Calls != 3 || v.Completed != 2 || v.Cancelled != 1 {
		t.Fatalf("counts wrong: %+v", v)
	}
	// avg over the two accepted = (60+180)/2 = 120
	if v.AvgResponseSecs < 119 || v.AvgResponseSecs > 121 {
		t.Fatalf("avg response should be ~120s, got %v", v.AvgResponseSecs)
	}
	// within-2min = 1 of 3 → 33.3%
	if v.WithinTwoMin != 1 {
		t.Fatalf("within-2min: want 1, got %d", v.WithinTwoMin)
	}
	if v.WithinTwoMinPct < 33 || v.WithinTwoMinPct > 34 {
		t.Fatalf("within-2min pct: want ~33.3, got %v", v.WithinTwoMinPct)
	}
}

func TestIntegration_SalesByDay_PaidOnly(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, branch := seedBusinessBranch(t, h)
	now := time.Now().Add(-1 * time.Hour)
	seedOrder(t, h, biz, branch, "S-1", "served", "paid", 50000, 0, 0, 0, now)
	seedOrder(t, h, biz, branch, "S-2", "served", "paid", 25000, 0, 0, 0, now)
	seedOrder(t, h, biz, branch, "S-3", "incoming", "unpaid", 99999, 0, 0, 0, now) // excluded (unpaid)

	r := liveService(h).Sales(ctx, biz, nil, window())
	if !r.IsOk() {
		t.Fatalf("sales failed")
	}
	var totalOrders int64
	var totalGross int64
	for _, p := range r.Value() {
		totalOrders += p.Orders
		totalGross += p.Gross.Amount()
	}
	if totalOrders != 2 || totalGross != 75000 {
		t.Fatalf("sales should count only paid orders: orders=%d gross=%d", totalOrders, totalGross)
	}
}

// ===================== FLAG-21: itemized / per-entity / comparison =====================

func seedOrderLine(t *testing.T, h *testinfra.Harness, orderID, itemID uuid.UUID, name string, qty int, unit, lineTotal int64) {
	t.Helper()
	_, err := h.Pool.Exec(context.Background(),
		`INSERT INTO order_lines (order_id, item_id, item_name_snapshot, qty, unit_price_minor, line_total_minor)
		 VALUES ($1,$2,$3,$4,$5,$6)`, orderID, itemID, name, qty, unit, lineTotal)
	if err != nil {
		t.Fatalf("seed order line %s: %v", name, err)
	}
}

func orderID(t *testing.T, h *testinfra.Harness, ref string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := h.Pool.QueryRow(context.Background(), `SELECT id FROM orders WHERE ref=$1`, ref).Scan(&id); err != nil {
		t.Fatalf("lookup order %s: %v", ref, err)
	}
	return id
}

func TestIntegration_SalesByItem_TopLowestPaidOnly(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, branch := seedBusinessBranch(t, h)
	now := time.Now().Add(-1 * time.Hour)
	seedOrder(t, h, biz, branch, "I-1", "served", "paid", 400000, 0, 0, 0, now)
	seedOrder(t, h, biz, branch, "I-2", "served", "paid", 250000, 0, 0, 0, now)
	seedOrder(t, h, biz, branch, "I-3", "incoming", "unpaid", 999999, 0, 0, 0, now) // unpaid, excluded

	jollof, suya := uuid.New(), uuid.New()
	seedOrderLine(t, h, orderID(t, h, "I-1"), jollof, "Jollof", 3, 100000, 300000)
	seedOrderLine(t, h, orderID(t, h, "I-1"), suya, "Suya", 2, 50000, 100000)
	seedOrderLine(t, h, orderID(t, h, "I-2"), jollof, "Jollof", 1, 100000, 100000)
	seedOrderLine(t, h, orderID(t, h, "I-3"), suya, "Suya", 9, 50000, 450000) // on an unpaid order → ignored

	r := liveService(h).SalesByItem(ctx, biz, nil, window(), 0)
	if !r.IsOk() {
		t.Fatalf("sales by item failed: %v", r.Failure().Code.Identity)
	}
	v := r.Value()
	if len(v.Items) != 2 {
		t.Fatalf("want 2 items (unpaid order's lines excluded), got %d", len(v.Items))
	}
	// Jollof: 300000+100000 = 400000 gross, 4 units → top. Suya: 100000 → lowest.
	if v.Top == nil || v.Top.Name != "Jollof" || v.Top.Gross.Amount() != 400000 || v.Top.Qty != 4 {
		t.Fatalf("top item wrong: %+v", v.Top)
	}
	if v.Lowest == nil || v.Lowest.Name != "Suya" || v.Lowest.Gross.Amount() != 100000 {
		t.Fatalf("lowest item wrong: %+v", v.Lowest)
	}
}

func seedCallFull(t *testing.T, h *testinfra.Harness, biz, branch uuid.UUID, status string, created time.Time, accepted *time.Time, acceptedBy, reasonID *uuid.UUID) {
	t.Helper()
	_, err := h.Pool.Exec(context.Background(),
		`INSERT INTO calls (business_id, branch_id, status, created_at, accepted_at, accepted_by, reason_id)
		 VALUES ($1,$2,$3,$4,$5,$6,$7)`, biz, branch, status, created, accepted, acceptedBy, reasonID)
	if err != nil {
		t.Fatalf("seed full call: %v", err)
	}
}

func seedUser(t *testing.T, h *testinfra.Harness, biz uuid.UUID, name, email string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := h.Pool.QueryRow(context.Background(),
		`INSERT INTO users (business_id, name, email) VALUES ($1,$2,$3) RETURNING id`, biz, name, email).Scan(&id); err != nil {
		t.Fatalf("seed user %s: %v", name, err)
	}
	return id
}

func seedReason(t *testing.T, h *testinfra.Harness, biz uuid.UUID, label string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := h.Pool.QueryRow(context.Background(),
		`INSERT INTO call_reasons (business_id, label) VALUES ($1,$2) RETURNING id`, biz, label).Scan(&id); err != nil {
		t.Fatalf("seed reason %s: %v", label, err)
	}
	return id
}

func TestIntegration_WaiterCallsBreakdown_ByWaiterAndReason(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, branch := seedBusinessBranch(t, h)
	now := time.Now().Add(-1 * time.Hour)
	acc := now.Add(time.Minute)

	ada := seedUser(t, h, biz, "Ada", "ada@diner.test")
	cutlery := seedReason(t, h, biz, "Need cutlery")

	// two calls accepted by Ada (one done), one accepted call with no reason, one unaccepted call
	seedCallFull(t, h, biz, branch, "done", now, &acc, &ada, &cutlery)
	seedCallFull(t, h, biz, branch, "accepted", now, &acc, &ada, &cutlery)
	seedCallFull(t, h, biz, branch, "done", now, &acc, &ada, nil)   // no reason → Unspecified bucket
	seedCallFull(t, h, biz, branch, "waiting", now, nil, nil, nil)  // unaccepted → no waiter row

	r := liveService(h).WaiterCallsBreakdown(ctx, biz, nil, window())
	if !r.IsOk() {
		t.Fatalf("breakdown failed: %v", r.Failure().Code.Identity)
	}
	v := r.Value()
	if len(v.ByWaiter) != 1 || v.ByWaiter[0].Name != "Ada" || v.ByWaiter[0].Calls != 3 {
		t.Fatalf("by-waiter wrong (only accepted calls, one waiter): %+v", v.ByWaiter)
	}
	if v.ByWaiter[0].Completed != 2 {
		t.Fatalf("Ada completed should be 2, got %d", v.ByWaiter[0].Completed)
	}
	// reasons: "Need cutlery" (2) + Unspecified (2: the no-reason accepted + the unaccepted waiting)
	var cutleryCalls, unspecCalls int64
	for _, rs := range v.ByReason {
		switch rs.Label {
		case "Need cutlery":
			cutleryCalls = rs.Calls
		case "Unspecified":
			unspecCalls = rs.Calls
		}
	}
	if cutleryCalls != 2 || unspecCalls != 2 {
		t.Fatalf("by-reason wrong: cutlery=%d unspecified=%d (rows=%+v)", cutleryCalls, unspecCalls, v.ByReason)
	}
}

func TestIntegration_SummaryCompare_PreviousWindow(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, branch := seedBusinessBranch(t, h)
	// current window: last 24h. previous window: the 24h before that.
	rng := Range{From: time.Now().Add(-24 * time.Hour), To: time.Now()}
	inCurrent := time.Now().Add(-2 * time.Hour)
	inPrev := time.Now().Add(-30 * time.Hour)

	seedOrder(t, h, biz, branch, "C-1", "served", "paid", 150000, 0, 0, 0, inCurrent)
	seedOrder(t, h, biz, branch, "C-2", "served", "paid", 50000, 0, 0, 0, inCurrent)
	seedOrder(t, h, biz, branch, "P-1", "served", "paid", 100000, 0, 0, 0, inPrev)

	r := liveService(h).SummaryCompare(ctx, biz, nil, rng)
	if !r.IsOk() {
		t.Fatalf("compare failed: %v", r.Failure().Code.Identity)
	}
	v := r.Value()
	if v.Current.Orders != 2 || v.Previous.Orders != 1 {
		t.Fatalf("window split wrong: cur=%d prev=%d", v.Current.Orders, v.Previous.Orders)
	}
	// current paidGross 200000 vs previous 100000 → +100%
	if v.Deltas.PaidGross == nil || *v.Deltas.PaidGross != 100 {
		t.Fatalf("paidGross delta should be +100%%, got %v", v.Deltas.PaidGross)
	}
}

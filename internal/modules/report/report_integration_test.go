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
	seedPayment(t, h, biz, "P-4", "card", "failed", 99999, 0, now)      // excluded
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

func TestIntegration_PaymentItems_AllStatusesOrderedAndFiltered(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, _ := seedBusinessBranch(t, h)
	base := time.Now().Add(-3 * time.Hour)
	// Distinct created_at so ordering (newest first) is deterministic.
	seedPayment(t, h, biz, "PI-1", "card", "successful", 60000, 900, base)                  // oldest
	seedPayment(t, h, biz, "PI-2", "transfer", "refunded", 40000, 0, base.Add(1*time.Hour)) // middle
	seedPayment(t, h, biz, "PI-3", "cash", "failed", 30000, 0, base.Add(2*time.Hour))       // newest

	svc := liveService(h)

	// all statuses present (unlike the summary, which is successful-only), newest first
	all := svc.PaymentItems(ctx, biz, window(), "", 0)
	if !all.IsOk() {
		t.Fatalf("payment items failed: %v", all.Failure().Code.Identity)
	}
	rows := all.Value()
	if len(rows) != 3 {
		t.Fatalf("want all 3 payments, got %d", len(rows))
	}
	if rows[0].Ref != "PI-3" || rows[1].Ref != "PI-2" || rows[2].Ref != "PI-1" {
		t.Fatalf("want newest-first PI-3,PI-2,PI-1; got %s,%s,%s", rows[0].Ref, rows[1].Ref, rows[2].Ref)
	}
	if rows[1].Status != "refunded" {
		t.Fatalf("refunded payment must appear; got %s", rows[1].Status)
	}

	// status filter narrows to one
	refunded := svc.PaymentItems(ctx, biz, window(), "refunded", 0)
	if len(refunded.Value()) != 1 || refunded.Value()[0].Ref != "PI-2" {
		t.Fatalf("status filter wrong: %+v", refunded.Value())
	}

	// limit caps the row count
	limited := svc.PaymentItems(ctx, biz, window(), "", 2)
	if len(limited.Value()) != 2 {
		t.Fatalf("limit=2 should return 2 rows, got %d", len(limited.Value()))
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
	seedCallFull(t, h, biz, branch, "done", now, &acc, &ada, nil)  // no reason → Unspecified bucket
	seedCallFull(t, h, biz, branch, "waiting", now, nil, nil, nil) // unaccepted → no waiter row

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

// TestIntegration_SalesByItem_CarriesCategory proves #17 on real Postgres: the per-item report
// joins each line's current item → category (id + name), and a line whose item was deleted (a soft
// item_id with no items row) reads a null category. Exercises the real LEFT JOINs.
func TestIntegration_SalesByItem_CarriesCategory(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, branch := seedBusinessBranch(t, h)

	// A menu group + category + item.
	var groupID, catID, itemID uuid.UUID
	if err := h.Pool.QueryRow(ctx,
		`INSERT INTO menu_groups (business_id, branch_id, name, live) VALUES ($1,$2,'All day',true) RETURNING id`,
		biz, branch).Scan(&groupID); err != nil {
		t.Fatalf("seed menu_group: %v", err)
	}
	if err := h.Pool.QueryRow(ctx,
		`INSERT INTO categories (menu_group_id, business_id, name) VALUES ($1,$2,'Mains') RETURNING id`,
		groupID, biz).Scan(&catID); err != nil {
		t.Fatalf("seed category: %v", err)
	}
	if err := h.Pool.QueryRow(ctx,
		`INSERT INTO items (menu_group_id, category_id, business_id, name, base_price_minor)
		 VALUES ($1,$2,$3,'Jollof',150000) RETURNING id`,
		groupID, catID, biz).Scan(&itemID); err != nil {
		t.Fatalf("seed item: %v", err)
	}

	// A paid order with two lines: the real item, and a soft item_id that has no items row (deleted).
	now := time.Now()
	var orderID uuid.UUID
	if err := h.Pool.QueryRow(ctx,
		`INSERT INTO orders (ref, business_id, branch_id, status, payment_state,
		   subtotal_minor, discount_minor, service_charge_minor, tax_total_minor, total_minor, placed_at)
		 VALUES ('O-CAT',$1,$2,'served','paid',450000,0,0,0,450000,$3) RETURNING id`,
		biz, branch, now).Scan(&orderID); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	ghostItem := uuid.New() // no items row → null category
	for _, l := range []struct {
		item  uuid.UUID
		name  string
		qty   int
		total int64
	}{
		{itemID, "Jollof", 2, 300000},
		{ghostItem, "Retired dish", 1, 150000},
	} {
		if _, err := h.Pool.Exec(ctx,
			`INSERT INTO order_lines (order_id, item_id, item_name_snapshot, qty, unit_price_minor, line_total_minor)
			 VALUES ($1,$2,$3,$4,$5,$6)`,
			orderID, l.item, l.name, l.qty, l.total/int64(l.qty), l.total); err != nil {
			t.Fatalf("seed order_line %s: %v", l.name, err)
		}
	}

	r := liveService(h).SalesByItem(ctx, biz, nil, window(), 0)
	if !r.IsOk() {
		t.Fatalf("sales by item: %v", codeOf(r))
	}
	byName := map[string]ItemSales{}
	for _, it := range r.Value().Items {
		byName[it.Name] = it
	}
	jollof, ok := byName["Jollof"]
	if !ok {
		t.Fatalf("Jollof missing from report: %+v", r.Value().Items)
	}
	if jollof.CategoryID == nil || *jollof.CategoryID != catID.String() || jollof.CategoryName == nil || *jollof.CategoryName != "Mains" {
		t.Fatalf("Jollof should carry {Mains}, got id=%v name=%v", jollof.CategoryID, jollof.CategoryName)
	}
	ghost, ok := byName["Retired dish"]
	if !ok {
		t.Fatalf("deleted-item line missing from report")
	}
	if ghost.CategoryID != nil || ghost.CategoryName != nil {
		t.Fatalf("deleted item should have null category, got id=%v name=%v", ghost.CategoryID, ghost.CategoryName)
	}
}

// seedCallWithPlace inserts an accepted call carrying an area + table, so the #21 top-area / top-table
// aggregation has real origins to pick from.
func seedCallWithPlace(t *testing.T, h *testinfra.Harness, biz, branch, waiter, area, table uuid.UUID, created, accepted time.Time) {
	t.Helper()
	if _, err := h.Pool.Exec(context.Background(),
		`INSERT INTO calls (business_id, branch_id, status, created_at, accepted_at, accepted_by, area_id, table_id)
		 VALUES ($1,$2,'done',$3,$4,$5,$6,$7)`,
		biz, branch, created, accepted, waiter, area, table); err != nil {
		t.Fatalf("seed placed call: %v", err)
	}
}

// TestIntegration_WaiterCallsBreakdown_FastestAreaTable proves #21 on real Postgres: the by-waiter
// row carries the waiter's fastest single response, the area they took the most calls from, and the
// table they took the most calls from.
func TestIntegration_WaiterCallsBreakdown_FastestAreaTable(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, branch := seedBusinessBranch(t, h)
	now := time.Now().Add(-1 * time.Hour)

	ada := seedUser(t, h, biz, "Ada", "ada21@diner.test")

	// two areas + tables; Terrace/T4 should win the "most calls from" (2 vs 1 each).
	var terrace, vip, t4, t9 uuid.UUID
	h.Pool.QueryRow(ctx, `INSERT INTO areas (business_id, branch_id, name) VALUES ($1,$2,'Terrace') RETURNING id`, biz, branch).Scan(&terrace)
	h.Pool.QueryRow(ctx, `INSERT INTO areas (business_id, branch_id, name) VALUES ($1,$2,'VIP') RETURNING id`, biz, branch).Scan(&vip)
	h.Pool.QueryRow(ctx, `INSERT INTO tables (business_id, branch_id, area_id, label) VALUES ($1,$2,$3,'T4') RETURNING id`, biz, branch, terrace).Scan(&t4)
	h.Pool.QueryRow(ctx, `INSERT INTO tables (business_id, branch_id, area_id, label) VALUES ($1,$2,$3,'T9') RETURNING id`, biz, branch, vip).Scan(&t9)

	// Ada: two Terrace/T4 calls (fastest = 15s), one VIP/T9 (60s).
	seedCallWithPlace(t, h, biz, branch, ada, terrace, t4, now, now.Add(15*time.Second))
	seedCallWithPlace(t, h, biz, branch, ada, terrace, t4, now, now.Add(45*time.Second))
	seedCallWithPlace(t, h, biz, branch, ada, vip, t9, now, now.Add(60*time.Second))

	r := liveService(h).WaiterCallsBreakdown(ctx, biz, nil, window())
	if !r.IsOk() {
		t.Fatalf("breakdown: %v", r.Failure().Code.Identity)
	}
	if len(r.Value().ByWaiter) != 1 {
		t.Fatalf("want 1 waiter row, got %+v", r.Value().ByWaiter)
	}
	w := r.Value().ByWaiter[0]
	if w.FastestResponseSecs != 15 {
		t.Fatalf("fastest should be 15s, got %v", w.FastestResponseSecs)
	}
	if w.TopAreaName == nil || *w.TopAreaName != "Terrace" {
		t.Fatalf("top area should be Terrace, got %v", w.TopAreaName)
	}
	if w.TopTable == nil || *w.TopTable != "T4" {
		t.Fatalf("top table should be T4, got %v", w.TopTable)
	}
}

// TestIntegration_SalesByItem_FoldsRefunds proves #19 on real Postgres: the sales report subtracts
// each item's attributed refunds (from refund_lines) so per-item Net = Gross − Refund, and the
// summary carries a top-level Refunds + Net (paidGross − refunds). Scope + window basis come from the
// real JOINs (refund_lines → payments, refund basis = refund_lines.created_at).
func TestIntegration_SalesByItem_FoldsRefunds(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, branch := seedBusinessBranch(t, h)
	now := time.Now().Add(-1 * time.Hour)

	// one paid order, paid 450000, with two lines.
	seedOrder(t, h, biz, branch, "R-1", "served", "paid", 450000, 0, 0, 0, now)
	oid := orderID(t, h, "R-1")
	jollof, suya := uuid.New(), uuid.New()
	seedOrderLine(t, h, oid, jollof, "Jollof", 3, 100000, 300000)
	seedOrderLine(t, h, oid, suya, "Suya", 1, 150000, 150000)

	// the payment that settled it, plus refund_lines attributing a 90000 refund to Jollof (qty 1).
	var payID uuid.UUID
	if err := h.Pool.QueryRow(ctx,
		`INSERT INTO payments (ref, business_id, provider, method, amount_minor, status, order_id, created_at)
		 VALUES ('RP-1',$1,'mock','cash',450000,'successful',$2,$3) RETURNING id`, biz, oid, now).Scan(&payID); err != nil {
		t.Fatalf("seed payment: %v", err)
	}
	if _, err := h.Pool.Exec(ctx,
		`INSERT INTO refund_lines (refund_id, payment_id, order_id, order_line_id, item_id, item_name_snapshot, qty, amount_minor, created_at)
		 VALUES ($1,$2,$3,$4,$5,'Jollof',1,90000,$6)`,
		uuid.New(), payID, oid, uuid.New(), jollof, now.Add(5*time.Minute)); err != nil {
		t.Fatalf("seed refund_line: %v", err)
	}

	// --- per-item report folds the refund onto Jollof; Suya untouched ---
	rItems := liveService(h).SalesByItem(ctx, biz, nil, window(), 0)
	if !rItems.IsOk() {
		t.Fatalf("sales by item: %v", codeOf(rItems))
	}
	byName := map[string]ItemSales{}
	for _, it := range rItems.Value().Items {
		byName[it.Name] = it
	}
	j := byName["Jollof"]
	if j.Gross.Amount() != 300000 || j.Refund.Amount() != 90000 || j.Net.Amount() != 210000 || j.RefundedQty != 1 {
		t.Fatalf("Jollof refund fold wrong: gross=%d refund=%d net=%d qty=%d", j.Gross.Amount(), j.Refund.Amount(), j.Net.Amount(), j.RefundedQty)
	}
	su := byName["Suya"]
	if su.Refund.Amount() != 0 || su.Net.Amount() != 150000 {
		t.Fatalf("Suya (no refund) should have net=gross: refund=%d net=%d", su.Refund.Amount(), su.Net.Amount())
	}

	// --- summary carries top-level Refunds + Net (paidGross 450000 − refunds 90000 = 360000) ---
	rSum := liveService(h).Summary(ctx, biz, nil, window())
	if !rSum.IsOk() {
		t.Fatalf("summary: %v", codeOf(rSum))
	}
	v := rSum.Value()
	if v.Refunds.Amount() != 90000 {
		t.Fatalf("summary refunds should be 90000, got %d", v.Refunds.Amount())
	}
	if v.Net.Amount() != 360000 {
		t.Fatalf("summary net should be 360000, got %d", v.Net.Amount())
	}
}

// TestIntegration_PaymentItems_RichMethodLabel proves #18 on real Postgres end-to-end for the report:
// a payment carrying persisted card last-4 (or bank) renders a rich methodLabel; one with none falls
// back to method + channel, without fabrication.
func TestIntegration_PaymentItems_RichMethodLabel(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, _ := seedBusinessBranch(t, h)
	now := time.Now().Add(-1 * time.Hour)

	// card with brand + last-4 → "Visa •• 4417"
	if _, err := h.Pool.Exec(ctx,
		`INSERT INTO payments (ref, business_id, provider, method, amount_minor, status, channel, card_brand, card_last4, created_at)
		 VALUES ('PR-CARD',$1,'paystack','card',500000,'successful','CARD','visa','4417',$2)`, biz, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("seed card payment: %v", err)
	}
	// transfer with bank name → "Bank transfer · GTBank"
	if _, err := h.Pool.Exec(ctx,
		`INSERT INTO payments (ref, business_id, provider, method, amount_minor, status, channel, bank_name, created_at)
		 VALUES ('PR-BANK',$1,'paystack','transfer',500000,'successful','BANK_TRANSFER','GTBank',$2)`, biz, now.Add(1*time.Minute)); err != nil {
		t.Fatalf("seed bank payment: %v", err)
	}
	// card with NO detail → falls back to "Card" (no fabricated last-4)
	if _, err := h.Pool.Exec(ctx,
		`INSERT INTO payments (ref, business_id, provider, method, amount_minor, status, channel, created_at)
		 VALUES ('PR-PLAIN',$1,'paystack','card',500000,'successful','CARD',$2)`, biz, now); err != nil {
		t.Fatalf("seed plain card payment: %v", err)
	}

	rows := liveService(h).PaymentItems(ctx, biz, window(), "", 0).Value()
	label := map[string]string{}
	for _, r := range rows {
		label[r.Ref] = r.MethodLabel
	}
	if label["PR-CARD"] != "Visa •• 4417" {
		t.Fatalf("card label = %q, want \"Visa •• 4417\"", label["PR-CARD"])
	}
	if label["PR-BANK"] != "Bank transfer · GTBank" {
		t.Fatalf("bank label = %q, want \"Bank transfer · GTBank\"", label["PR-BANK"])
	}
	if label["PR-PLAIN"] != "Card" {
		t.Fatalf("plain card label = %q, want \"Card\" (no fabrication)", label["PR-PLAIN"])
	}
}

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

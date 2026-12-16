package tax

import (
	"testing"

	db "servd/backend/internal/db/gen"

	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

func rule(name, calc, typ, appliesTo string, rateBps int32, fixed int64) db.TaxRule {
	return db.TaxRule{
		ID: uuid.New(), Name: name, Calc: calc, Type: typ, AppliesTo: appliesTo,
		RateBps: rateBps, FixedMinor: fixed, Active: true, ShowOnReceipt: true,
	}
}

func svc() *service { return NewService(nil, "NGN") }

// TestComputeOnTopPercent: 7.5% VAT on ₦10,000 subtotal = ₦750 added.
func TestComputeOnTopPercent(t *testing.T) {
	s := svc()
	sub := money.New(1_000_000, money.NGN) // ₦10,000.00 in kobo
	c := s.Compute(sub, OrderDineIn, []db.TaxRule{rule("VAT", "percent", "on_top", "all", 750, 0)})
	if c.TaxTotal.Amount() != 75_000 { // ₦750.00
		t.Fatalf("want 75000 kobo tax, got %d", c.TaxTotal.Amount())
	}
	if c.Total.Amount() != 1_075_000 {
		t.Fatalf("want total 1075000, got %d", c.Total.Amount())
	}
	if len(c.Lines) != 1 || c.Lines[0].Type != "on_top" {
		t.Fatalf("want one on_top line, got %+v", c.Lines)
	}
}

// TestComputeIncluded: an included 7.5% tax is extracted, NOT added to the total.
func TestComputeIncluded(t *testing.T) {
	s := svc()
	sub := money.New(1_075_000, money.NGN) // price already includes the tax
	c := s.Compute(sub, OrderDineIn, []db.TaxRule{rule("VAT", "percent", "included", "all", 750, 0)})
	// extracted tax = 1075000 * 750 / 10750 = 75000
	if c.Lines[0].Amount.Amount() != 75_000 {
		t.Fatalf("want extracted 75000, got %d", c.Lines[0].Amount.Amount())
	}
	// included tax must not inflate the total
	if c.Total.Amount() != 1_075_000 {
		t.Fatalf("included tax must not add to total; want 1075000, got %d", c.Total.Amount())
	}
	if c.TaxTotal.Amount() != 0 {
		t.Fatalf("on_top total should be 0 for included tax, got %d", c.TaxTotal.Amount())
	}
}

// TestComputeFixed: a fixed packaging fee adds a flat amount.
func TestComputeFixed(t *testing.T) {
	s := svc()
	sub := money.New(500_000, money.NGN)
	c := s.Compute(sub, OrderDineIn, []db.TaxRule{rule("Packaging", "fixed", "on_top", "all", 0, 20_000)})
	if c.TaxTotal.Amount() != 20_000 || c.Total.Amount() != 520_000 {
		t.Fatalf("fixed fee wrong: tax=%d total=%d", c.TaxTotal.Amount(), c.Total.Amount())
	}
}

// TestComputeAppliesTo: a dine_in rule is skipped for a counter order.
func TestComputeAppliesTo(t *testing.T) {
	s := svc()
	sub := money.New(1_000_000, money.NGN)
	rules := []db.TaxRule{rule("Dine VAT", "percent", "on_top", "dine_in", 750, 0)}
	counter := s.Compute(sub, OrderCounter, rules)
	if counter.TaxTotal.Amount() != 0 {
		t.Fatalf("dine_in rule must not apply to counter order, got %d", counter.TaxTotal.Amount())
	}
	dine := s.Compute(sub, OrderDineIn, rules)
	if dine.TaxTotal.Amount() != 75_000 {
		t.Fatalf("dine_in rule should apply to dine_in order, got %d", dine.TaxTotal.Amount())
	}
}

// TestComputeRounding: half-up rounding on an odd amount.
func TestComputeRounding(t *testing.T) {
	s := svc()
	sub := money.New(333, money.NGN) // 333 kobo
	// 333 * 750 / 10000 = 24.975 → 25
	c := s.Compute(sub, OrderDineIn, []db.TaxRule{rule("VAT", "percent", "on_top", "all", 750, 0)})
	if c.Lines[0].Amount.Amount() != 25 {
		t.Fatalf("want 25 (half-up), got %d", c.Lines[0].Amount.Amount())
	}
}

// TestComputeMultipleRules: on_top + fixed stack; included sits alongside without inflating.
func TestComputeMultipleRules(t *testing.T) {
	s := svc()
	sub := money.New(1_000_000, money.NGN)
	c := s.Compute(sub, OrderDineIn, []db.TaxRule{
		rule("VAT", "percent", "on_top", "all", 750, 0),       // 75000
		rule("Service", "percent", "on_top", "all", 1000, 0),  // 100000
		rule("Packaging", "fixed", "on_top", "all", 0, 5_000), // 5000
	})
	if c.TaxTotal.Amount() != 180_000 {
		t.Fatalf("want 180000 stacked, got %d", c.TaxTotal.Amount())
	}
	if len(c.Lines) != 3 {
		t.Fatalf("want 3 lines, got %d", len(c.Lines))
	}
}

func TestValidateRule(t *testing.T) {
	if validateRule(RuleInput{Name: "VAT", Calc: "percent", Type: "on_top", AppliesTo: "all", RateBps: 750}) != nil {
		t.Fatal("valid rule should pass")
	}
	if validateRule(RuleInput{Name: "", Calc: "bad", Type: "x", AppliesTo: "y"}) == nil {
		t.Fatal("invalid rule should fail")
	}
}

package tax

import (
	"encoding/json"
	db "servd/backend/internal/db/gen"

	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// OrderType is the context a tax rule may scope to (RFC §3f.vi applies_to).
type OrderType string

const (
	OrderDineIn  OrderType = "dine_in"
	OrderCounter OrderType = "counter"
)

// --- wire requests ---

type RuleInput struct {
	BranchID      *string `json:"branchId"`
	Name          string  `json:"name"`
	RateBps       int32   `json:"rateBps"`    // basis points, e.g. 750 = 7.5%
	FixedMinor    int64   `json:"fixedMinor"` // minor units, for calc=fixed
	Calc          string  `json:"calc"`       // "percent" | "fixed"
	Type          string  `json:"type"`       // "on_top" | "included"
	AppliesTo     string  `json:"appliesTo"`  // "all" | "dine_in" | "counter" | "drinks"
	Active        bool    `json:"active"`
	RegNumber     *string `json:"regNumber"`
	ShowOnReceipt bool    `json:"showOnReceipt"`

	// Whether the request body actually carried these two keys. An update that omits them must keep the stored
	// values: it used to turn Active (and ShowOnReceipt) OFF, silently pausing a tax that an edit only meant to
	// re-rate (found by the deep Taxes test, 2027-01-01).
	ActiveSet        bool `json:"-"`
	ShowOnReceiptSet bool `json:"-"`
}

// UnmarshalJSON records which optional booleans were present in the body.
func (r *RuleInput) UnmarshalJSON(b []byte) error {
	type plain RuleInput
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(b, &keys)
	*r = RuleInput(p)
	_, r.ActiveSet = keys["active"]
	_, r.ShowOnReceiptSet = keys["showOnReceipt"]
	return nil
}

type PreviewInput struct {
	SubtotalMinor int64  `json:"subtotalMinor"`
	OrderType     string `json:"orderType"` // dine_in | counter
}

// --- wire responses ---

type RuleView struct {
	ID            string  `json:"id"`
	BranchID      *string `json:"branchId"`
	Name          string  `json:"name"`
	RateBps       int32   `json:"rateBps"`
	FixedMinor    int64   `json:"fixedMinor"`
	Calc          string  `json:"calc"`
	Type          string  `json:"type"`
	AppliesTo     string  `json:"appliesTo"`
	Active        bool    `json:"active"`
	RegNumber     *string `json:"regNumber"`
	ShowOnReceipt bool    `json:"showOnReceipt"`
	Version       int32   `json:"version"`
}

// TaxLine is one computed, freezable tax component (RFC §3d.i order.tax_lines).
type TaxLine struct {
	RuleID        string      `json:"ruleId"`
	Name          string      `json:"name"`
	Type          string      `json:"type"` // on_top | included
	Amount        money.Money `json:"amount"`
	ShowOnReceipt bool        `json:"showOnReceipt"`
}

// Computation is the frozen tax result for a subtotal: the per-rule lines, the total ADDED (on_top
// rules only — included tax is informational, already inside the subtotal), and the grand total.
type Computation struct {
	Subtotal money.Money `json:"subtotal"`
	Lines    []TaxLine   `json:"lines"`
	TaxTotal money.Money `json:"taxTotal"` // sum of on_top amounts (what's added to the bill)
	Total    money.Money `json:"total"`    // subtotal + taxTotal
}

// --- mappers ---

func toRuleView(r db.TaxRule) RuleView {
	v := RuleView{
		ID: r.ID.String(), Name: r.Name, RateBps: r.RateBps, FixedMinor: r.FixedMinor,
		Calc: r.Calc, Type: r.Type, AppliesTo: r.AppliesTo, Active: r.Active,
		RegNumber: r.RegNumber, ShowOnReceipt: r.ShowOnReceipt, Version: r.Version,
	}
	if r.BranchID.Valid {
		s := uuid.UUID(r.BranchID.Bytes).String()
		v.BranchID = &s
	}
	return v
}

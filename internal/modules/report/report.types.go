package report

import (
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// Range is the resolved [From, To) window a report covers.
type Range struct {
	From time.Time
	To   time.Time
}

// --- wire responses ---

// SummaryView rolls up orders + money for the window (RFC §4.6 Summary). Money as Money objects so
// the frontend formats per currency.
type SummaryView struct {
	Orders       int64       `json:"orders"`
	PaidOrders   int64       `json:"paidOrders"`
	VoidedOrders int64       `json:"voidedOrders"`
	Gross        money.Money `json:"gross"`
	Tax          money.Money `json:"tax"`
	ServiceCharge money.Money `json:"serviceCharge"`
	Discount     money.Money `json:"discount"`
	PaidGross    money.Money `json:"paidGross"`
	From         string      `json:"from"`
	To           string      `json:"to"`
}

// SalesPoint is one day of the sales chart.
type SalesPoint struct {
	Day    string      `json:"day"`
	Orders int64       `json:"orders"`
	Gross  money.Money `json:"gross"`
}

// PaymentSlice is one method's share of the payment mix.
type PaymentSlice struct {
	Method   string      `json:"method"`
	Payments int64       `json:"payments"`
	Amount   money.Money `json:"amount"`
	Fee      money.Money `json:"fee"`
}

// WaiterCallsView is the call-service report (RFC §10i).
type WaiterCallsView struct {
	Calls            int64   `json:"calls"`
	Completed        int64   `json:"completed"`
	Cancelled        int64   `json:"cancelled"`
	AvgResponseSecs  float64 `json:"avgResponseSeconds"`
	WithinTwoMin     int64   `json:"withinTwoMin"`
	WithinTwoMinPct  float64 `json:"withinTwoMinPct"`
	From             string  `json:"from"`
	To               string  `json:"to"`
}

// ItemSales is one menu item's sales over the window (FLAG-21 per-item breakdown).
type ItemSales struct {
	ItemID string      `json:"itemId"`
	Name   string      `json:"name"`
	Qty    int64       `json:"qty"`
	Orders int64       `json:"orders"`
	Gross  money.Money `json:"gross"`
}

// ItemSalesView is the per-item report: the full list (best-selling first) plus convenience
// top/lowest slices the UI's "best/lowest selling item" tiles bind to directly.
type ItemSalesView struct {
	Items  []ItemSales `json:"items"`
	Top    *ItemSales  `json:"top"`    // best-selling by revenue, nil if no sales
	Lowest *ItemSales  `json:"lowest"` // lowest-selling by revenue, nil if no sales
	From   string      `json:"from"`
	To     string      `json:"to"`
}

// WaiterCallStat is one waiter's handled-call stats (FLAG-21 per-waiter breakdown).
type WaiterCallStat struct {
	WaiterID        string  `json:"waiterId"`
	Name            string  `json:"name"`
	Calls           int64   `json:"calls"`
	Completed       int64   `json:"completed"`
	AvgResponseSecs float64 `json:"avgResponseSeconds"`
}

// ReasonStat is one call-reason's volume (FLAG-21 per-reason breakdown).
type ReasonStat struct {
	ReasonID  string `json:"reasonId"` // "" when the guest picked no reason
	Label     string `json:"label"`    // "Unspecified" for the no-reason bucket
	Calls     int64  `json:"calls"`
	Completed int64  `json:"completed"`
}

// WaiterCallsBreakdown is the by-waiter + by-reason report (FLAG-21), alongside the headline totals.
type WaiterCallsBreakdown struct {
	ByWaiter []WaiterCallStat `json:"byWaiter"`
	ByReason []ReasonStat     `json:"byReason"`
	From     string           `json:"from"`
	To       string           `json:"to"`
}

// SummaryComparison pairs a window's summary with the immediately preceding equal-length window and
// the key period-over-period deltas (FLAG-21: the UI's "↑ 12% vs last period" indicators). Deltas
// are signed percentages; a delta is nil when the previous period had a zero base (no % is
// meaningful) so the UI shows "—" rather than a fabricated figure.
type SummaryComparison struct {
	Current  SummaryView  `json:"current"`
	Previous SummaryView  `json:"previous"`
	Deltas   SummaryDelta `json:"deltas"`
}

// SummaryDelta holds signed percentage changes vs the previous period. nil = previous base was zero.
type SummaryDelta struct {
	Orders    *float64 `json:"orders"`
	PaidGross *float64 `json:"paidGross"`
	Gross     *float64 `json:"gross"`
}

// --- mappers ---

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func toSummary(r db.ReportOrderSummaryRow, cur money.Currency, rng Range) SummaryView {
	return SummaryView{
		Orders: r.Orders, PaidOrders: r.PaidOrders, VoidedOrders: r.VoidedOrders,
		Gross:         money.New(r.GrossMinor, cur),
		Tax:           money.New(r.TaxMinor, cur),
		ServiceCharge: money.New(r.ServiceMinor, cur),
		Discount:      money.New(r.DiscountMinor, cur),
		PaidGross:     money.New(r.PaidGrossMinor, cur),
		From:          iso(rng.From), To: iso(rng.To),
	}
}

func toSalesPoint(r db.ReportSalesByDayRow, cur money.Currency) SalesPoint {
	return SalesPoint{Day: iso(r.Day), Orders: r.Orders, Gross: money.New(r.GrossMinor, cur)}
}

func toPaymentSlice(r db.ReportPaymentsByMethodRow, cur money.Currency) PaymentSlice {
	return PaymentSlice{
		Method: r.Method, Payments: r.Payments,
		Amount: money.New(r.AmountMinor, cur), Fee: money.New(r.FeeMinor, cur),
	}
}

func toWaiterCalls(r db.ReportWaiterCallsRow, rng Range) WaiterCallsView {
	pct := 0.0
	if r.Calls > 0 {
		pct = float64(r.WithinTwoMin) / float64(r.Calls) * 100
	}
	return WaiterCallsView{
		Calls: r.Calls, Completed: r.Completed, Cancelled: r.Cancelled,
		AvgResponseSecs: r.AvgResponseSeconds, WithinTwoMin: r.WithinTwoMin, WithinTwoMinPct: pct,
		From: iso(rng.From), To: iso(rng.To),
	}
}

func toItemSales(r db.ReportSalesByItemRow, cur money.Currency) ItemSales {
	return ItemSales{
		ItemID: r.ItemID.String(), Name: r.ItemName, Qty: r.Qty, Orders: r.Orders,
		Gross: money.New(r.GrossMinor, cur),
	}
}

func toWaiterStat(r db.ReportWaiterCallsByWaiterRow) WaiterCallStat {
	id := ""
	if r.WaiterID.Valid {
		id = uuid.UUID(r.WaiterID.Bytes).String()
	}
	return WaiterCallStat{
		WaiterID: id, Name: r.WaiterName, Calls: r.Calls, Completed: r.Completed,
		AvgResponseSecs: r.AvgResponseSeconds,
	}
}

func toReasonStat(r db.ReportWaiterCallsByReasonRow) ReasonStat {
	id, label := "", r.ReasonLabel
	if r.ReasonID.Valid {
		id = uuid.UUID(r.ReasonID.Bytes).String()
	}
	if label == "" { // NULL reason_id or a reason since deleted
		label = "Unspecified"
	}
	return ReasonStat{ReasonID: id, Label: label, Calls: r.Calls, Completed: r.Completed}
}

// pctDelta returns the signed percentage change from prev to cur, or nil when prev is zero (no
// percentage is meaningful against a zero base — the UI renders "—").
func pctDelta(cur, prev int64) *float64 {
	if prev == 0 {
		return nil
	}
	d := (float64(cur) - float64(prev)) / float64(prev) * 100
	return &d
}

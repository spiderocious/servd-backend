package report

import (
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"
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

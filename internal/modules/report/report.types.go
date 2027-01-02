package report

import (
	"strings"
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

// lagos is the restaurants' wall clock today (Nigeria does not observe daylight saving).
var lagos = time.FixedZone("WAT", 3600)

// RangeFromCode resolves a range shorthand (today|7d|30d|90d|mtd) to a window ending at `now`. Unknown
// codes fall back to the last 30 days. Exported so the async export worker (no gin context) resolves
// the SAME windows the request-time controller does.
func RangeFromCode(code string, now time.Time) Range {
	// "Today" and "month to date" start at midnight on the RESTAURANT's clock (Lagos, UTC+1, no daylight
	// saving), not UTC midnight: otherwise an order at 00:30 Lagos time is counted in yesterday (QA RP-25).
	local := now.In(lagos)
	switch code {
	case "today":
		return Range{From: time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, lagos), To: now}
	case "7d":
		return Range{From: now.AddDate(0, 0, -7), To: now}
	case "90d":
		return Range{From: now.AddDate(0, 0, -90), To: now}
	case "mtd":
		return Range{From: time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, lagos), To: now}
	default: // "30d" and anything unrecognised
		return Range{From: now.AddDate(0, 0, -30), To: now}
	}
}

// RangeLabel is the human window caption for a range code, e.g. "Last 7 days · 15 Dec – 21 Dec".
func RangeLabel(code string, rng Range) string {
	name := map[string]string{
		"today": "Today", "7d": "Last 7 days", "30d": "Last 30 days", "90d": "Last 90 days", "mtd": "Month to date",
	}[code]
	if name == "" {
		name = "Last 30 days"
	}
	return name + " · " + rng.From.Format("2 Jan") + " – " + rng.To.Format("2 Jan 2006")
}

// NormalizeRangeCode maps any input to a known code (default "30d"), so a stored range_code is one of
// the fixed set.
func NormalizeRangeCode(code string) string {
	switch code {
	case "today", "7d", "30d", "90d", "mtd":
		return code
	default:
		return "30d"
	}
}

// --- wire responses ---

// SummaryView rolls up orders + money for the window (RFC §4.6 Summary). Money as Money objects so
// the frontend formats per currency.
type SummaryView struct {
	Orders        int64       `json:"orders"`
	PaidOrders    int64       `json:"paidOrders"`
	VoidedOrders  int64       `json:"voidedOrders"`
	Gross         money.Money `json:"gross"`
	Tax           money.Money `json:"tax"`
	ServiceCharge money.Money `json:"serviceCharge"`
	Discount      money.Money `json:"discount"`
	Refunds       money.Money `json:"refunds"` // #19: total refunded in the window (attributed refund lines)
	PaidGross     money.Money `json:"paidGross"`
	Net           money.Money `json:"net"` // #19: paidGross − refunds (money actually kept)
	From          string      `json:"from"`
	To            string      `json:"to"`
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

// PaymentItemView is one line in the owner's itemized payments history (#18) — distinct from the
// per-method summary cards (PaymentSlice). `method` is the stored category (card|transfer|ussd|cash)
// and `methodLabel` is a human label derived from method + the coarse provider `channel` (the finest
// detail the schema stores). The richer "Card •• 4417" / "Bank transfer · GTBank" / "USSD · *737#"
// strings in the design are NOT backed by stored data (card last-4, bank name and USSD code live
// only in the provider's payload, never persisted), so this view does not fabricate them: it carries
// method/channel/methodLabel, and the FE renders what is real.
type PaymentItemView struct {
	ID          string      `json:"id"`
	Ref         string      `json:"ref"`      // SV-PAY-… payment reference
	OrderID     *string     `json:"orderId"`  // null for non-order payments (e.g. subscription)
	OrderRef    *string     `json:"orderRef"` // human SV-ORD-… when linked to an order
	Method      string      `json:"method"`   // card | transfer | ussd | cash
	Channel     *string     `json:"channel"`  // coarse provider channel (CARD | BANK_TRANSFER | …) or null
	MethodLabel string      `json:"methodLabel"`
	Provider    string      `json:"provider"`
	Amount      money.Money `json:"amount"`
	Fee         money.Money `json:"fee"`
	Status      string      `json:"status"` // successful | refunded | failed | partial | pending
	CreatedAt   string      `json:"createdAt"`
	PaidAt      *string     `json:"paidAt"`
}

// WaiterCallsView is the call-service report (RFC §10i).
type WaiterCallsView struct {
	Calls           int64   `json:"calls"`
	Completed       int64   `json:"completed"`
	Cancelled       int64   `json:"cancelled"`
	AvgResponseSecs float64 `json:"avgResponseSeconds"`
	WithinTwoMin    int64   `json:"withinTwoMin"`
	WithinTwoMinPct float64 `json:"withinTwoMinPct"`
	From            string  `json:"from"`
	To              string  `json:"to"`
}

// PrepTimeView is the honest kitchen prep-time report: the average seconds a ticket took from
// started_at to ready_at, over tickets that actually reached 'ready', plus the sample size
// (readyTickets) that average was computed from. avgPrepSeconds is 0 when no ticket qualified.
type PrepTimeView struct {
	ReadyTickets   int64   `json:"readyTickets"`
	AvgPrepSeconds float64 `json:"avgPrepSeconds"`
	From           string  `json:"from"`
	To             string  `json:"to"`
}

// ItemSales is one menu item's sales over the window (FLAG-21 per-item breakdown).
type ItemSales struct {
	ItemID       string      `json:"itemId"`
	Name         string      `json:"name"`
	CategoryID   *string     `json:"categoryId"`   // #17: item's current category; null if the item was deleted
	CategoryName *string     `json:"categoryName"` // #17: current category name; null if deleted
	Qty          int64       `json:"qty"`
	Orders       int64       `json:"orders"`
	Gross        money.Money `json:"gross"`
	Refund       money.Money `json:"refund"`      // #19: amount refunded against this item in the window
	RefundedQty  int64       `json:"refundedQty"` // #19: qty attributed to full-line refunds
	Net          money.Money `json:"net"`         // #19: gross − refund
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
	WaiterID            string  `json:"waiterId"`
	Name                string  `json:"name"`
	Calls               int64   `json:"calls"`
	Completed           int64   `json:"completed"`
	AvgResponseSecs     float64 `json:"avgResponseSeconds"`
	FastestResponseSecs float64 `json:"fastestResponseSeconds"` // #21: the waiter's single quickest accept
	TopAreaName         *string `json:"topAreaName"`            // #21: area they handled the most calls from; null if none carried an area
	TopTable            *string `json:"topTable"`               // #21: "most calls from" table label; null if none carried a table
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

func toSummary(r db.ReportOrderSummaryRow, refundedMinor int64, cur money.Currency, rng Range) SummaryView {
	return SummaryView{
		Orders: r.Orders, PaidOrders: r.PaidOrders, VoidedOrders: r.VoidedOrders,
		Gross:         money.New(r.GrossMinor, cur),
		Tax:           money.New(r.TaxMinor, cur),
		ServiceCharge: money.New(r.ServiceMinor, cur),
		Discount:      money.New(r.DiscountMinor, cur),
		Refunds:       money.New(refundedMinor, cur), // #19
		PaidGross:     money.New(r.PaidGrossMinor, cur),
		Net:           money.New(r.PaidGrossMinor-refundedMinor, cur), // #19: money actually kept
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

// methodLabel renders a human, honest label from the stored method + coarse channel. It never
// invents detail the schema doesn't hold (no card last-4, bank name, or USSD code).
// methodLabel builds the human method label for the Payments history. #18: when the provider
// reported masked detail (card brand + last-4, sending bank, USSD short-code), it is woven in —
// "Visa •• 4417", "Bank transfer · GTBank", "USSD · *737#". With no such detail it falls back to the
// method + coarse channel, never fabricating a last-4 or bank.
func methodLabel(method string, channel, cardBrand, cardLast4, bankName, ussdCode *string) string {
	base := map[string]string{
		"card": "Card", "transfer": "Bank transfer", "ussd": "USSD", "cash": "Cash",
	}[method]
	if base == "" {
		base = method
	}
	switch method {
	case "card":
		if nn(cardLast4) != "" {
			brand := base
			if b := nn(cardBrand); b != "" {
				brand = title(b) // "visa" → "Visa"
			}
			return brand + " •• " + nn(cardLast4)
		}
	case "transfer":
		if nn(bankName) != "" {
			return base + " · " + nn(bankName)
		}
	case "ussd":
		if nn(ussdCode) != "" {
			return base + " · " + nn(ussdCode)
		}
	}
	if channel != nil && *channel != "" && !strings.EqualFold(*channel, method) {
		return base + " · " + *channel
	}
	return base
}

func nn(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func title(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func toPaymentItem(r db.ReportPaymentItemsRow, cur money.Currency) PaymentItemView {
	v := PaymentItemView{
		ID:          r.ID.String(),
		Ref:         r.Ref,
		OrderRef:    r.OrderRef,
		Method:      r.Method,
		Channel:     r.Channel,
		MethodLabel: methodLabel(r.Method, r.Channel, r.CardBrand, r.CardLast4, r.BankName, r.UssdCode),
		Provider:    r.Provider,
		Amount:      money.New(r.AmountMinor, cur),
		Fee:         money.New(r.FeeMinor, cur),
		Status:      r.Status,
		CreatedAt:   iso(r.CreatedAt),
	}
	if r.OrderID.Valid {
		s := uuid.UUID(r.OrderID.Bytes).String()
		v.OrderID = &s
	}
	if r.PaidAt != nil {
		s := iso(*r.PaidAt)
		v.PaidAt = &s
	}
	return v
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

func toPrepTime(r db.ReportPrepTimeRow, rng Range) PrepTimeView {
	return PrepTimeView{
		ReadyTickets:   r.ReadyTickets,
		AvgPrepSeconds: r.AvgPrepSeconds,
		From:           iso(rng.From), To: iso(rng.To),
	}
}

func toItemSales(r db.ReportSalesByItemRow, cur money.Currency) ItemSales {
	v := ItemSales{
		ItemID: r.ItemID.String(), Name: r.ItemName, Qty: r.Qty, Orders: r.Orders,
		Gross: money.New(r.GrossMinor, cur),
	}
	if r.CategoryID.Valid { // #17: current category (null when the item was deleted)
		cid := uuid.UUID(r.CategoryID.Bytes).String()
		v.CategoryID = &cid
	}
	v.CategoryName = r.CategoryName
	return v
}

func toWaiterStat(r db.ReportWaiterCallsByWaiterRow) WaiterCallStat {
	id := ""
	if r.WaiterID.Valid {
		id = uuid.UUID(r.WaiterID.Bytes).String()
	}
	return WaiterCallStat{
		WaiterID: id, Name: r.WaiterName, Calls: r.Calls, Completed: r.Completed,
		AvgResponseSecs:     r.AvgResponseSeconds,
		FastestResponseSecs: r.FastestResponseSeconds, // #21
		TopAreaName:         nilIfBlank(r.TopAreaName),
		TopTable:            nilIfBlank(r.TopTableLabel),
	}
}

// nilIfBlank maps a coalesced-to-empty string back to a null pointer (#21: "no area/table" reads as
// null on the wire, not as an empty string).
func nilIfBlank(s string) *string {
	if s == "" {
		return nil
	}
	return &s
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

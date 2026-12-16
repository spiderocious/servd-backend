// Package money is the Money value object (RFC §4c): an integer amount in MINOR units (kobo for
// NGN) plus a currency code. NO FLOATS, EVER — all arithmetic is integer. It serialises to
// {amount, currency, currencyCode}, never a formatted string; an amount beyond the JS-safe
// integer range serialises its `amount` as a string so a JS client can't silently lose precision.
// The server stores and reasons in each amount's native currency; display conversion happens in
// the UI via GET /config/rates.
package money

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

// Currency is an ISO-4217 code. NGN today; the type exists so multi-currency is a data change,
// not a code change.
type Currency string

const (
	NGN Currency = "NGN"
)

// minorUnits maps a currency to its number of decimal places. NGN = 2 (kobo).
var minorUnits = map[Currency]int{
	NGN: 2,
}

// Decimals returns the minor-unit exponent for a currency (default 2 if unknown).
func (c Currency) Decimals() int {
	if d, ok := minorUnits[c]; ok {
		return d
	}
	return 2
}

// Money is an amount in minor units + its currency. The zero value is 0 of an empty currency;
// use New / Zero to construct a well-formed value.
type Money struct {
	amount   int64
	currency Currency
}

// New builds Money from minor units (e.g. New(150000, NGN) = ₦1,500.00).
func New(amountMinor int64, c Currency) Money { return Money{amount: amountMinor, currency: c} }

// Zero is 0 of the given currency.
func Zero(c Currency) Money { return Money{amount: 0, currency: c} }

// Amount returns the raw minor-unit amount.
func (m Money) Amount() int64 { return m.amount }

// Currency returns the currency code.
func (m Money) Currency() Currency { return m.currency }

// IsZero reports a zero amount.
func (m Money) IsZero() bool { return m.amount == 0 }

// Add returns m+other. It panics on a currency mismatch — mixing currencies is a programming
// error the ledger must never commit, so failing loud at the seam is correct.
func (m Money) Add(other Money) Money {
	m.mustSameCurrency(other)
	return Money{amount: m.amount + other.amount, currency: m.currency}
}

// Sub returns m-other (same-currency guard as Add).
func (m Money) Sub(other Money) Money {
	m.mustSameCurrency(other)
	return Money{amount: m.amount - other.amount, currency: m.currency}
}

// MulInt scales by an integer quantity (e.g. unit price × qty). No floats.
func (m Money) MulInt(q int64) Money {
	return Money{amount: m.amount * q, currency: m.currency}
}

// Neg returns -m (for a reversal journal line).
func (m Money) Neg() Money { return Money{amount: -m.amount, currency: m.currency} }

// Equal reports value+currency equality.
func (m Money) Equal(other Money) bool {
	return m.amount == other.amount && m.currency == other.currency
}

// Cmp reports -1, 0, +1 (same-currency guard).
func (m Money) Cmp(other Money) int {
	m.mustSameCurrency(other)
	switch {
	case m.amount < other.amount:
		return -1
	case m.amount > other.amount:
		return 1
	default:
		return 0
	}
}

func (m Money) mustSameCurrency(other Money) {
	if m.currency != other.currency {
		panic(fmt.Sprintf("money: currency mismatch %q vs %q", m.currency, other.currency))
	}
}

// --- JSON wire form (RFC §4c.ii) ---------------------------------------------
// {"amount": 150000, "currency": "NGN", "currencyCode": "NGN"}.
// `amount` serialises as a NUMBER within the JS-safe range and as a STRING beyond it, so a JS
// client never silently rounds a large int64. `currency` and `currencyCode` are both emitted for
// the frontend's convenience (it reads currencyCode).

const jsSafeMaxInt = int64(9007199254740991) // 2^53 - 1

type wire struct {
	Amount       json.RawMessage `json:"amount"`
	Currency     Currency        `json:"currency"`
	CurrencyCode Currency        `json:"currencyCode"`
}

// MarshalJSON implements the wire form.
func (m Money) MarshalJSON() ([]byte, error) {
	var amt json.RawMessage
	if m.amount > jsSafeMaxInt || m.amount < -jsSafeMaxInt {
		amt = json.RawMessage(strconv.Quote(strconv.FormatInt(m.amount, 10)))
	} else {
		amt = json.RawMessage(strconv.FormatInt(m.amount, 10))
	}
	cur := m.currency
	if cur == "" {
		cur = NGN
	}
	return json.Marshal(wire{Amount: amt, Currency: cur, CurrencyCode: cur})
}

// UnmarshalJSON accepts `amount` as either a number or a string (mirroring MarshalJSON).
func (m *Money) UnmarshalJSON(b []byte) error {
	var w wire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	raw := string(w.Amount)
	if len(raw) >= 2 && raw[0] == '"' {
		unq, err := strconv.Unquote(raw)
		if err != nil {
			return fmt.Errorf("money: bad amount string: %w", err)
		}
		raw = unq
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return fmt.Errorf("money: amount must be an integer in minor units: %w", err)
	}
	cur := w.Currency
	if cur == "" {
		cur = w.CurrencyCode
	}
	if cur == "" {
		cur = NGN
	}
	m.amount = n
	m.currency = cur
	return nil
}

// Major returns the amount as major units for display/logging ONLY (never for arithmetic or
// storage). It is a float purely for human-readable output at the edge.
func (m Money) Major() float64 {
	return float64(m.amount) / math.Pow10(m.currency.Decimals())
}

// String is a debug representation (not the wire form, not for the UI).
func (m Money) String() string {
	return fmt.Sprintf("%s %.*f", m.currency, m.currency.Decimals(), m.Major())
}

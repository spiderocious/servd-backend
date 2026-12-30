package wallet

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// Scheme is a wallet's behaviour policy (sprint 015 §5e), stored as the wallets.scheme jsonb (a Go
// string under the sqlc jsonb→string override). These helpers read it without pulling a dependency
// into the engine. A missing/empty/invalid scheme reads as its zero value — never an error on the
// post path (a corrupt scheme must not block money movement; it just means "no special policy").

// ClearingWindow is the per-method hold a wallet applies before pending clears to available.
type ClearingWindow struct {
	Card     string `json:"card"`     // e.g. "24h"
	Transfer string `json:"transfer"` // e.g. "0"
	Cash     string `json:"cash"`     // e.g. "0"
}

// AutoPayout is the owner's scheme.auto_payout block (sprint 015 §8/§9).
type AutoPayout struct {
	Enabled        bool   `json:"enabled"`
	Time           string `json:"time"`      // "HH:MM", restaurant-local send time
	AccountID      string `json:"accountId"` // the default payout account
	MinAmountMinor int64  `json:"minAmountMinor"`
	// Frequency is how often it runs: "daily" (default), "weekdays" (Mon–Fri) or "weekly" (on Weekday).
	Frequency string `json:"frequency,omitempty"`
	// Weekday is the day for weekly runs, 0 = Sunday … 6 = Saturday (default Monday).
	Weekday int `json:"weekday,omitempty"`
	// LastPeriod is the Lagos calendar day (YYYY-MM-DD) the last automatic payout was created for — the
	// once-per-period guard. Written by the worker, preserved by owner edits.
	LastPeriod string `json:"last_period,omitempty"`
}

const (
	FreqDaily    = "daily"
	FreqWeekdays = "weekdays"
	FreqWeekly   = "weekly"
)

// Lagos is Africa/Lagos (WAT, UTC+1, no DST). A fixed zone, so the worker image needs no tzdata.
var Lagos = time.FixedZone("WAT", 3600)

// ParseClock parses "HH:MM" (24h) into hour and minute.
func ParseClock(s string) (int, int, bool) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return 0, 0, false
	}
	h, e1 := strconv.Atoi(parts[0])
	m, e2 := strconv.Atoi(parts[1])
	if e1 != nil || e2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, false
	}
	return h, m, true
}

// NormaliseSchedule fills defaults and reports whether the schedule is valid.
func (a *AutoPayout) NormaliseSchedule() bool {
	if a.Frequency == "" {
		a.Frequency = FreqDaily
	}
	if a.Time == "" {
		a.Time = "06:00"
	}
	if _, _, ok := ParseClock(a.Time); !ok {
		return false
	}
	switch a.Frequency {
	case FreqDaily, FreqWeekdays:
		a.Weekday = 0
	case FreqWeekly:
		if a.Weekday < 0 || a.Weekday > 6 {
			return false
		}
	default:
		return false
	}
	return true
}

// SameSchedule reports whether two policies run on the same schedule (frequency, weekday, time).
func (a AutoPayout) SameSchedule(b AutoPayout) bool {
	x, y := a, b
	x.NormaliseSchedule()
	y.NormaliseSchedule()
	return x.Frequency == y.Frequency && x.Weekday == y.Weekday && x.Time == y.Time
}

// AutoPayoutDue reports whether an automatic payout should be created now, and for which period. Times are
// Lagos time. A run is due once the chosen clock time has passed on an eligible day and nothing has been created
// for that day yet — so a worker that was down at 06:00 catches up later the SAME day, and a business gets at most
// one automatic payout per period. Enabling after today's time does not fire today (see SetOwnerAutoPayout).
func AutoPayoutDue(a AutoPayout, now time.Time) (bool, string) {
	if !a.Enabled || !a.NormaliseSchedule() {
		return false, ""
	}
	h, m, _ := ParseClock(a.Time)
	local := now.In(Lagos)
	period := local.Format("2006-01-02")
	switch a.Frequency {
	case FreqWeekdays:
		if wd := local.Weekday(); wd == time.Saturday || wd == time.Sunday {
			return false, period
		}
	case FreqWeekly:
		if int(local.Weekday()) != a.Weekday {
			return false, period
		}
	}
	at := time.Date(local.Year(), local.Month(), local.Day(), h, m, 0, 0, Lagos)
	if local.Before(at) || a.LastPeriod == period {
		return false, period
	}
	return true, period
}

// schemeDoc is the full parsed scheme.
type schemeDoc struct {
	ClearingWindow *ClearingWindow `json:"clearing_window"`
	AllowNegative  bool            `json:"allow_negative"`
	AutoPayout     *AutoPayout     `json:"auto_payout"`
}

func parseScheme(s string) schemeDoc {
	var d schemeDoc
	if s == "" {
		return d
	}
	_ = json.Unmarshal([]byte(s), &d) // best-effort: a bad scheme reads as defaults
	return d
}

// schemeBool reads a top-level boolean flag (used by the engine for allow_negative).
func schemeBool(s, key string) bool {
	if s == "" {
		return false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return false
	}
	raw, ok := m[key]
	if !ok {
		return false
	}
	var b bool
	_ = json.Unmarshal(raw, &b)
	return b
}

// SchemeAutoPayout extracts the auto_payout block (nil when absent/disabled-at-parse).
func SchemeAutoPayout(s string) *AutoPayout { return parseScheme(s).AutoPayout }

// SchemeClearingWindow extracts the clearing_window block (nil when absent).
func SchemeClearingWindow(s string) *ClearingWindow { return parseScheme(s).ClearingWindow }

// MarshalScheme renders a scheme doc back to a jsonb string (for SetWalletScheme). Used by the owner
// auto-payout toggle and admin edits; a nil input yields "{}".
func MarshalScheme(clearing *ClearingWindow, allowNegative bool, auto *AutoPayout) string {
	d := schemeDoc{ClearingWindow: clearing, AllowNegative: allowNegative, AutoPayout: auto}
	b, err := json.Marshal(d)
	if err != nil {
		return "{}"
	}
	return string(b)
}

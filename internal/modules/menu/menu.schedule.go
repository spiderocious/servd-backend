package menu

import (
	"encoding/json"
	"time"
)

// scheduleWindow is one entry of a menu group's `schedule` JSON array (the owner app writes
// `[{days:[1,2,3], start:"11:00", end:"16:00"}]`; days are 0=Sun … 6=Sat; an empty array ⇒ always).
type scheduleWindow struct {
	Days  []int  `json:"days"`
	Start string `json:"start"`
	End   string `json:"end"`
}

func hhmmMinutes(s string) (int, bool) {
	if len(s) < 4 {
		return 0, false
	}
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

func hasDay(days []int, d int) bool {
	if len(days) == 0 {
		return true // no days listed ⇒ every day
	}
	for _, x := range days {
		if x == d {
			return true
		}
	}
	return false
}

// shownAt reports whether a group with this raw `schedule` JSON is inside its schedule at `now`
// (already converted to the business's local time). An empty/unparseable schedule is "always shown" —
// the same reading the owner UI gives it. A window whose end is not after its start crosses midnight
// (e.g. 18:00→02:00): it covers the evening of a listed day AND the early hours of the day after it.
func shownAt(schedule string, now time.Time) bool {
	var windows []scheduleWindow
	if err := json.Unmarshal([]byte(schedule), &windows); err != nil || len(windows) == 0 {
		return true
	}
	today := int(now.Weekday())
	yesterday := (today + 6) % 7
	mins := now.Hour()*60 + now.Minute()
	for _, w := range windows {
		start, okS := hhmmMinutes(w.Start)
		end, okE := hhmmMinutes(w.End)
		if !okS || !okE {
			// A window with no usable clock times is a whole-day rule on its listed days.
			if hasDay(w.Days, today) {
				return true
			}
			continue
		}
		if start < end {
			if hasDay(w.Days, today) && mins >= start && mins < end {
				return true
			}
			continue
		}
		if (hasDay(w.Days, today) && mins >= start) || (hasDay(w.Days, yesterday) && mins < end) {
			return true
		}
	}
	return false
}

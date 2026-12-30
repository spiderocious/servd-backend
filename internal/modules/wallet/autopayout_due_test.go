package wallet

import (
	"testing"
	"time"
)

func lagosAt(y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, Lagos)
}

func TestAutoPayoutDue_DailyOncePerPeriod(t *testing.T) {
	a := AutoPayout{Enabled: true, Time: "06:00", Frequency: FreqDaily}
	if due, _ := AutoPayoutDue(a, lagosAt(2026, 12, 30, 5, 59)); due {
		t.Fatal("before the chosen time must not be due")
	}
	due, period := AutoPayoutDue(a, lagosAt(2026, 12, 30, 6, 0))
	if !due || period != "2026-12-30" {
		t.Fatalf("at the chosen time it is due for today, got due=%v period=%s", due, period)
	}
	// Catch-up later the same day after the worker was down at 06:00.
	if due, _ := AutoPayoutDue(a, lagosAt(2026, 12, 30, 17, 30)); !due {
		t.Fatal("must catch up later the same day")
	}
	// Already created for today → not again.
	a.LastPeriod = "2026-12-30"
	if due, _ := AutoPayoutDue(a, lagosAt(2026, 12, 30, 23, 59)); due {
		t.Fatal("at most one payout per period")
	}
	// Next day it's due again.
	if due, _ := AutoPayoutDue(a, lagosAt(2026, 12, 31, 6, 0)); !due {
		t.Fatal("next day must be due again")
	}
}

func TestAutoPayoutDue_WeekdaysAndWeekly(t *testing.T) {
	wk := AutoPayout{Enabled: true, Time: "06:00", Frequency: FreqWeekdays}
	// 2026-12-26 is a Saturday, 2026-12-28 a Monday.
	if due, _ := AutoPayoutDue(wk, lagosAt(2026, 12, 26, 12, 0)); due {
		t.Fatal("weekdays must skip Saturday")
	}
	if due, _ := AutoPayoutDue(wk, lagosAt(2026, 12, 27, 12, 0)); due {
		t.Fatal("weekdays must skip Sunday")
	}
	if due, _ := AutoPayoutDue(wk, lagosAt(2026, 12, 28, 6, 0)); !due {
		t.Fatal("weekdays must run Monday")
	}
	weekly := AutoPayout{Enabled: true, Time: "09:30", Frequency: FreqWeekly, Weekday: 1} // Monday
	if due, _ := AutoPayoutDue(weekly, lagosAt(2026, 12, 29, 12, 0)); due {
		t.Fatal("weekly(Mon) must not run Tuesday")
	}
	if due, _ := AutoPayoutDue(weekly, lagosAt(2026, 12, 28, 9, 29)); due {
		t.Fatal("weekly must wait for 09:30")
	}
	if due, _ := AutoPayoutDue(weekly, lagosAt(2026, 12, 28, 9, 30)); !due {
		t.Fatal("weekly(Mon 09:30) must run Monday 09:30")
	}
}

func TestAutoPayoutDue_UsesLagosNotUTC(t *testing.T) {
	a := AutoPayout{Enabled: true, Time: "06:00"}
	// 05:30 UTC = 06:30 Lagos → due; 04:30 UTC = 05:30 Lagos → not due.
	if due, _ := AutoPayoutDue(a, time.Date(2026, 12, 30, 5, 30, 0, 0, time.UTC)); !due {
		t.Fatal("05:30 UTC is 06:30 in Lagos → due")
	}
	if due, _ := AutoPayoutDue(a, time.Date(2026, 12, 30, 4, 30, 0, 0, time.UTC)); due {
		t.Fatal("04:30 UTC is 05:30 in Lagos → not due")
	}
}

func TestNormaliseSchedule(t *testing.T) {
	ok := AutoPayout{}
	if !ok.NormaliseSchedule() || ok.Frequency != FreqDaily || ok.Time != "06:00" {
		t.Fatalf("defaults should be daily 06:00, got %+v", ok)
	}
	for name, a := range map[string]AutoPayout{
		"bad time": {Time: "25:00"}, "bad freq": {Frequency: "monthly"}, "bad weekday": {Frequency: FreqWeekly, Weekday: 9},
	} {
		if a.NormaliseSchedule() {
			t.Fatalf("%s must be invalid", name)
		}
	}
}

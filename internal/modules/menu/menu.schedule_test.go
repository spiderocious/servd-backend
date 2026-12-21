package menu

import (
	"testing"
	"time"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse("2006-01-02 15:04", s) // 2026-12-21 is a Monday
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestShownAt(t *testing.T) {
	lunch := `[{"days":[1,2,3,4,5],"start":"11:00","end":"16:00"}]`
	late := `[{"days":[5],"start":"18:00","end":"02:00"}]` // Friday evening into Saturday small hours
	cases := []struct {
		name, sched, when string
		want              bool
	}{
		{"empty is always", `[]`, "2026-12-21 03:00", true},
		{"garbage is always", `not json`, "2026-12-21 03:00", true},
		{"inside weekday window", lunch, "2026-12-21 12:30", true}, // Mon
		{"before window", lunch, "2026-12-21 10:59", false},
		{"end is exclusive", lunch, "2026-12-21 16:00", false},
		{"wrong day", lunch, "2026-12-20 12:30", false},              // Sun
		{"overnight evening", late, "2026-12-25 23:00", true},        // Fri
		{"overnight after midnight", late, "2026-12-26 01:30", true}, // Sat
		{"overnight ends", late, "2026-12-26 02:00", false},
		{"overnight wrong day", late, "2026-12-21 23:00", false},
		{"no days = every day", `[{"start":"09:00","end":"10:00"}]`, "2026-12-20 09:30", true},
	}
	for _, c := range cases {
		if got := shownAt(c.sched, at(t, c.when)); got != c.want {
			t.Errorf("%s: shownAt(%s @ %s) = %v, want %v", c.name, c.sched, c.when, got, c.want)
		}
	}
}

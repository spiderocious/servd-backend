package lifecycleemails

import "testing"

// firstWord + comma + humanDate are the pure helpers; the Dispatch path needs a DB and is covered by
// integration. These guard the formatting the emails rely on.

func TestFirstWord(t *testing.T) {
	cases := map[string]string{"Amaka Okafor": "Amaka", "Chidi": "Chidi", "": "", " Leading": ""}
	for in, want := range cases {
		if got := firstWord(in); got != want {
			t.Errorf("firstWord(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestComma(t *testing.T) {
	cases := map[int64]string{0: "0", 25000: "25,000", 1250000: "1,250,000", 999: "999", 1000: "1,000"}
	for in, want := range cases {
		if got := comma(in); got != want {
			t.Errorf("comma(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestNgn(t *testing.T) {
	// ngn takes minor units (kobo); /100 → naira, then grouped.
	if got := ngn(2500000); got != "₦25,000" {
		t.Errorf("ngn(2500000) = %q, want ₦25,000", got)
	}
}

func TestHumanDate(t *testing.T) {
	if got := humanDate("2027-02-03T00:00:00Z"); got != "2027-02-03" {
		t.Errorf("humanDate iso = %q", got)
	}
	if got := humanDate(""); got == "" {
		t.Error("humanDate empty should give a friendly fallback")
	}
}

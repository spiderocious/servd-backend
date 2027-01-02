package order

import "testing"

func TestCanonicalNGPhone(t *testing.T) {
	for in, want := range map[string]string{
		"08034127781":    "+2348034127781",
		"8034127781":     "+2348034127781",
		"2348034127781":  "+2348034127781",
		"+2348034127781": "+2348034127781",
		"+14155552671":   "+14155552671", // not Nigerian: untouched
		"12345":          "12345",
		"0803412778":     "0803412778", // one digit short: untouched
	} {
		if got := canonicalNGPhone(in); got != want {
			t.Errorf("canonicalNGPhone(%q) = %q, want %q", in, got, want)
		}
	}
	p := "0803 412 7781"
	got, ok := cleanGuestPhone(&p)
	if !ok || *got != "+2348034127781" {
		t.Errorf("cleanGuestPhone(%q) = %v %v", p, got, ok)
	}
}

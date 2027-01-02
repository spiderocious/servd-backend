package order

import "testing"

func strp(s string) *string { return &s }

func TestCleanGuestPhone(t *testing.T) {
	cases := []struct {
		name   string
		in     *string
		want   *string // nil = expect nil phone
		wantOK bool
	}{
		{"nil is fine", nil, nil, true},
		{"blank is fine", strp("   "), nil, true},
		{"plain digits", strp("08031234567"), strp("+2348031234567"), true},
		{"strips spaces and dashes", strp("0803 123-4567"), strp("+2348031234567"), true},
		{"strips brackets and dots", strp("(080) 3123.4567"), strp("+2348031234567"), true},
		{"keeps leading plus", strp("+2348031234567"), strp("+2348031234567"), true},
		{"two identical real numbers normalise equal (spacing)", strp("0803 123 4567"), strp("+2348031234567"), true},
		{"letters rejected", strp("0803abc"), nil, false},
		{"plus only rejected", strp("+"), nil, false},
		{"too short rejected", strp("123"), nil, false},
		{"plus not at start rejected", strp("08+0"), nil, false},
		{"too long rejected", strp("+123456789012345678901234"), nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := cleanGuestPhone(c.in)
			if ok != c.wantOK {
				t.Fatalf("ok = %v, want %v", ok, c.wantOK)
			}
			if (got == nil) != (c.want == nil) {
				t.Fatalf("got %v, want %v (nil-ness mismatch)", got, c.want)
			}
			if got != nil && *got != *c.want {
				t.Fatalf("got %q, want %q", *got, *c.want)
			}
		})
	}
}

func TestCleanGuestPhoneGroupsConsistently(t *testing.T) {
	// The whole point: the same real number typed two ways must normalise to one key.
	a, okA := cleanGuestPhone(strp("0803 123 4567"))
	b, okB := cleanGuestPhone(strp("(0803)123-4567"))
	if !okA || !okB || a == nil || b == nil || *a != *b {
		t.Fatalf("expected equal normalised phones, got %v / %v", a, b)
	}
}

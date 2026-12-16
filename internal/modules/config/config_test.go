package config

import "testing"

func TestPpmToDecimal(t *testing.T) {
	cases := map[int64]string{
		1_000_000:    "1.000000",
		1_600_000_000: "1600.000000",
		1_500_000:    "1.500000",
		0:            "0.000000",
		2_050_000_000: "2050.000000",
	}
	for in, want := range cases {
		if got := ppmToDecimal(in); got != want {
			t.Errorf("ppmToDecimal(%d) = %q, want %q", in, got, want)
		}
	}
}

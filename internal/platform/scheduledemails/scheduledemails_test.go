package scheduledemails

import "testing"

func TestComma(t *testing.T) {
	cases := map[int64]string{0: "0", 42: "42", 1284: "1,284", 386400: "386,400", 1280000: "1,280,000"}
	for in, want := range cases {
		if got := comma(in); got != want {
			t.Errorf("comma(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestFirstWord(t *testing.T) {
	if firstWord("Amaka Okafor") != "Amaka" {
		t.Error("firstWord multi")
	}
	if firstWord("Chidi") != "Chidi" {
		t.Error("firstWord single")
	}
}

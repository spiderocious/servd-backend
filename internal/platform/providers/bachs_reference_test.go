package providers

import (
	"strings"
	"testing"
)

// Bachs refuses references outside [A-Za-z0-9._-]{1,128}; our payout key is "po:<uuid>".
func TestBachsReferenceIsAcceptable(t *testing.T) {
	got := bachsReference("po:3914a76e-f423-4c28-bd98-3208a0b346fa")
	if strings.ContainsAny(got, ": ") || got != "po-3914a76e-f423-4c28-bd98-3208a0b346fa" {
		t.Fatalf("got %q", got)
	}
	if bachsReference("po:3914a76e-f423-4c28-bd98-3208a0b346fa") != got {
		t.Fatal("must be deterministic")
	}
	if n := len(bachsReference(strings.Repeat("a b:c", 100))); n != 128 {
		t.Fatalf("must be capped at 128, got %d", n)
	}
}

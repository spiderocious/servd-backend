package geoip

import (
	"context"
	"testing"
)

func TestNoopResolvesNothing(t *testing.T) {
	r := NewNoop(nil)
	if r.Name() != "noop" {
		t.Fatalf("name = %q, want noop", r.Name())
	}
	for _, ip := range []string{"", "127.0.0.1", "102.89.1.1", "::1"} {
		loc, err := r.Lookup(context.Background(), ip)
		if err != nil {
			t.Fatalf("noop must never error, got %v for %q", err, ip)
		}
		if loc != "" {
			t.Fatalf("noop must resolve nothing, got %q for %q", loc, ip)
		}
	}
}

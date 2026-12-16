package money

import (
	"encoding/json"
	"testing"
)

func TestArithmetic(t *testing.T) {
	a := New(150000, NGN) // ₦1,500.00
	b := New(50000, NGN)  // ₦500.00

	if got := a.Add(b); got.Amount() != 200000 {
		t.Fatalf("Add: want 200000, got %d", got.Amount())
	}
	if got := a.Sub(b); got.Amount() != 100000 {
		t.Fatalf("Sub: want 100000, got %d", got.Amount())
	}
	if got := b.MulInt(3); got.Amount() != 150000 {
		t.Fatalf("MulInt: want 150000, got %d", got.Amount())
	}
	if got := a.Neg(); got.Amount() != -150000 {
		t.Fatalf("Neg: want -150000, got %d", got.Amount())
	}
}

func TestCmpAndEqual(t *testing.T) {
	a := New(100, NGN)
	b := New(200, NGN)
	if a.Cmp(b) != -1 || b.Cmp(a) != 1 || a.Cmp(a) != 0 {
		t.Fatalf("Cmp wrong")
	}
	if !a.Equal(New(100, NGN)) || a.Equal(b) {
		t.Fatalf("Equal wrong")
	}
}

func TestCurrencyMismatchPanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatalf("expected panic on currency mismatch")
		}
	}()
	New(100, NGN).Add(New(100, "USD"))
}

func TestJSONRoundTrip(t *testing.T) {
	m := New(150000, NGN)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"amount":150000,"currency":"NGN","currencyCode":"NGN"}`
	if string(b) != want {
		t.Fatalf("marshal:\n got %s\nwant %s", b, want)
	}
	var back Money
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Equal(m) {
		t.Fatalf("round-trip: got %v want %v", back, m)
	}
}

func TestJSONLargeAmountIsString(t *testing.T) {
	big := New(jsSafeMaxInt+1, NGN)
	b, err := json.Marshal(big)
	if err != nil {
		t.Fatal(err)
	}
	// amount must be quoted (a string) beyond the JS-safe range
	want := `{"amount":"9007199254740992","currency":"NGN","currencyCode":"NGN"}`
	if string(b) != want {
		t.Fatalf("large marshal:\n got %s\nwant %s", b, want)
	}
	var back Money
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Amount() != jsSafeMaxInt+1 {
		t.Fatalf("large round-trip: got %d", back.Amount())
	}
}

func TestUnmarshalAcceptsNumberOrString(t *testing.T) {
	for _, in := range []string{
		`{"amount":1500,"currency":"NGN"}`,
		`{"amount":"1500","currencyCode":"NGN"}`,
	} {
		var m Money
		if err := json.Unmarshal([]byte(in), &m); err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if m.Amount() != 1500 || m.Currency() != NGN {
			t.Fatalf("%s: got %d %s", in, m.Amount(), m.Currency())
		}
	}
}

package subscription

import "testing"

// TestSplitVATInclusive checks the 7.5% tax-inclusive split sums back to the total (no lost kobo).
func TestSplitVATInclusive(t *testing.T) {
	cases := []int64{0, 100, 1000, 1000000, 2500000, 999999, 1075}
	for _, total := range cases {
		sub, vat := splitVATInclusive(total)
		if sub+vat != total {
			t.Errorf("total=%d: subtotal(%d)+vat(%d)=%d, want %d", total, sub, vat, sub+vat, total)
		}
		if total > 0 && vat <= 0 {
			t.Errorf("total=%d: vat should be positive, got %d", total, vat)
		}
	}
	// 10,000.00 incl → VAT ≈ 697.67 → 698.00 (69767 kobo rounds to 69767; check the canonical sample)
	sub, vat := splitVATInclusive(1000000)
	if vat != 69767 {
		t.Errorf("₦10,000 incl: vat=%d kobo, want 69767", vat)
	}
	if sub != 930233 {
		t.Errorf("₦10,000 incl: subtotal=%d kobo, want 930233", sub)
	}
}

package payment

import (
	"testing"

	"servd/backend/internal/platform/ledger"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// signedByAccount folds a set of ledger entries into a per-account net movement, treating a debit as
// +amount and a credit as -amount. The sign convention is arbitrary for this test — all that matters
// is that capture and its reversing refund(s) cancel to zero on every account, which is true under
// any consistent convention.
func signedByAccount(lines []ledger.Entry) map[string]int64 {
	out := map[string]int64{}
	for _, l := range lines {
		amt := l.Amount.Amount()
		if l.Direction == "credit" {
			amt = -amt
		}
		out[l.AccountKind] += amt
	}
	return out
}

// assertBalanced checks debits == credits, the same invariant ledger.Post enforces before any write.
func assertBalanced(t *testing.T, lines []ledger.Entry) {
	t.Helper()
	var debit, credit int64
	for _, l := range lines {
		if l.Direction == "debit" {
			debit += l.Amount.Amount()
		} else {
			credit += l.Amount.Amount()
		}
	}
	if debit != credit {
		t.Fatalf("unbalanced post: debit=%d credit=%d lines=%+v", debit, credit, lines)
	}
}

// TestCaptureFullRefundRoundTripsToZero is the core FLAG-16 guard: a capture followed by a single
// full refund must leave every ledger account exactly where it started — no residue on available or
// platform_fee. Before the fix the refund drew the full gross out of available (which only received
// the net), leaving available permanently short by the fee.
func TestCaptureFullRefundRoundTripsToZero(t *testing.T) {
	const cur = money.NGN
	for _, gross := range []int64{250000, 100000, 1, 33, 999, 1234567, 100} {
		cap := captureLines(ledger.AccountReceivable, money.New(gross, cur))
		assertBalanced(t, cap)

		ref, fee := refundLines(cur, gross, 0, gross) // full refund, nothing refunded before
		assertBalanced(t, ref)

		net := signedByAccount(cap)
		for acct, delta := range signedByAccount(ref) {
			net[acct] += delta
		}
		for acct, residue := range net {
			if residue != 0 {
				t.Fatalf("gross=%d: account %q left with residue %d after capture+full refund (fee=%d)",
					gross, acct, residue, fee)
			}
		}
	}
}

// TestCaptureCashFullRefundRoundTripsToZero proves the same holds for a cash capture (source = cash,
// not receivable) — the fee is taken on cash sales too, so its refund must reverse it identically.
func TestCaptureCashFullRefundRoundTripsToZero(t *testing.T) {
	const cur = money.NGN
	const gross = int64(250000)
	cap := captureLines(ledger.AccountCash, money.New(gross, cur))
	ref, _ := refundLines(cur, gross, 0, gross)

	net := signedByAccount(cap)
	for acct, delta := range signedByAccount(ref) {
		net[acct] += delta
	}
	// cash and receivable differ between the two posts (capture debited cash; refund credits
	// receivable), so they will NOT be zero — only the fee-bearing accounts must round-trip. The
	// business-meaningful invariant is that available and platform_fee return to zero.
	if net[ledger.AccountAvailable] != 0 {
		t.Fatalf("available residue %d after cash capture + full refund", net[ledger.AccountAvailable])
	}
	if net[ledger.AccountPlatformFee] != 0 {
		t.Fatalf("platform_fee residue %d after cash capture + full refund", net[ledger.AccountPlatformFee])
	}
}

// TestPartialRefundsSumToFullRoundTrip proves the truncation true-up: a capture refunded across
// several partials must still net to zero on the fee-bearing accounts once the cumulative refund
// reaches the full gross, even though each partial computes its fee slice independently and the
// completing refund trues the remainder up.
func TestPartialRefundsSumToFullRoundTrip(t *testing.T) {
	const cur = money.NGN
	const gross = int64(250000)
	cap := captureLines(ledger.AccountReceivable, money.New(gross, cur))

	net := signedByAccount(cap)
	// three uneven partials that sum to gross: 100000 + 70000 + 80000
	var prior int64
	for _, amt := range []int64{100000, 70000, 80000} {
		ref, _ := refundLines(cur, gross, prior, amt)
		assertBalanced(t, ref)
		for acct, delta := range signedByAccount(ref) {
			net[acct] += delta
		}
		prior += amt
	}
	if net[ledger.AccountAvailable] != 0 {
		t.Fatalf("available residue %d after capture + partial refunds summing to gross", net[ledger.AccountAvailable])
	}
	if net[ledger.AccountPlatformFee] != 0 {
		t.Fatalf("platform_fee residue %d after capture + partial refunds summing to gross", net[ledger.AccountPlatformFee])
	}
	if net[ledger.AccountReceivable] != 0 {
		t.Fatalf("receivable residue %d after capture + partial refunds summing to gross", net[ledger.AccountReceivable])
	}
}

// TestPartialRefundNeverZeroesAvailableLine guards the ledger's positive-amount assertion: the
// available debit line (amt - fee) must always be > 0, so a partial refund never emits a zero line
// that would 500 the post. At 3% the net share is always ≥ 97% of a positive amount.
func TestPartialRefundNeverZeroesAvailableLine(t *testing.T) {
	const cur = money.NGN
	for _, amt := range []int64{1, 2, 33, 100, 999, 250000} {
		lines, _ := refundLines(cur, 1_000_000, 0, amt)
		for _, l := range lines {
			if l.Amount.Amount() <= 0 {
				t.Fatalf("amt=%d produced a non-positive ledger line %+v", amt, l)
			}
		}
	}
}

// TestTinyOrderRefundHasNoFeeLine: when gross is small enough that the 3% fee truncates to 0, capture
// posts no platform_fee line (BUG-05) and the refund must match — no fee line, available carries the
// whole amount both ways. gross=33 → fee = 33*300/10000 = 0.
func TestTinyOrderRefundHasNoFeeLine(t *testing.T) {
	const cur = money.NGN
	const gross = int64(33) // fee truncates to 0
	if feeOn(gross) != 0 {
		t.Fatalf("precondition failed: feeOn(%d)=%d, expected 0", gross, feeOn(gross))
	}
	lines, fee := refundLines(cur, gross, 0, gross)
	if fee != 0 {
		t.Fatalf("expected zero fee on tiny order, got %d", fee)
	}
	for _, l := range lines {
		if l.AccountKind == ledger.AccountPlatformFee {
			t.Fatalf("tiny-order refund should not touch platform_fee, got %+v", l)
		}
	}
}

// #19: apportionRefund splits a refund across order lines in proportion to each line's total, with
// the per-line amounts summing EXACTLY to the refund amount (no minor unit lost or invented).
func TestApportionRefund_SumsExactlyAndFullLineCarriesQty(t *testing.T) {
	rid, pid := uuid.New(), uuid.New()
	oid := uuid.New()
	// largest-first, as the query returns them. Totals: 300000 + 150000 + 50000 = 500000.
	lines := []RefundableLine{
		{OrderLineID: uuid.New(), ItemID: uuid.New(), ItemName: "Jollof", Qty: 2, LineTotalMinor: 300000},
		{OrderLineID: uuid.New(), ItemID: uuid.New(), ItemName: "Suya", Qty: 1, LineTotalMinor: 150000},
		{OrderLineID: uuid.New(), ItemID: uuid.New(), ItemName: "Water", Qty: 1, LineTotalMinor: 50000},
	}

	// Full refund (500000): each line fully refunded, qty carried, sum exact.
	full := apportionRefund(rid, pid, &oid, 500000, lines)
	var sum int64
	for _, w := range full {
		sum += w.AmountMinor
	}
	if sum != 500000 || len(full) != 3 {
		t.Fatalf("full refund should attribute all 500000 across 3 lines, got sum=%d n=%d", sum, len(full))
	}
	for i, w := range full {
		if w.AmountMinor != lines[i].LineTotalMinor || w.Qty != lines[i].Qty {
			t.Fatalf("full line %d should carry full amount+qty: %+v", i, w)
		}
	}

	// Partial refund of 100001 (odd, to force a rounding remainder): sum must still be exact.
	part := apportionRefund(rid, pid, &oid, 100001, lines)
	sum = 0
	for _, w := range part {
		sum += w.AmountMinor
		if w.Qty != 0 { // partial value split → no qty attribution
			t.Fatalf("partial line should carry qty 0, got %+v", w)
		}
	}
	if sum != 100001 {
		t.Fatalf("partial refund must sum to exactly 100001, got %d", sum)
	}
}

// #19: with no order lines (a non-order payment) apportionRefund writes nothing — the payment-level
// refund still stands.
func TestApportionRefund_NoLines(t *testing.T) {
	if got := apportionRefund(uuid.New(), uuid.New(), nil, 50000, nil); got != nil {
		t.Fatalf("no lines should attribute nothing, got %+v", got)
	}
}

package payment

import (
	"testing"

	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// walletKey identifies a wallet in a test fold: owner-type + owner-id + kind, so a business wallet and
// a platform wallet of the same kind never collide.
type walletKey struct {
	ownerType string
	ownerID   uuid.UUID
	kind      string
}

func keyOf(e wallet.Entry) walletKey {
	return walletKey{ownerType: e.Owner.Type, ownerID: e.Owner.ID, kind: e.Kind}
}

// signedByWallet folds entries into a per-wallet net (debit +, credit −). The sign convention is
// arbitrary; what matters is that a capture and its reversing refund cancel to 0 on EVERY wallet.
func signedByWallet(lines []wallet.Entry) map[walletKey]int64 {
	out := map[walletKey]int64{}
	for _, l := range lines {
		amt := l.Amount.Amount()
		if l.Direction == "credit" {
			amt = -amt
		}
		out[keyOf(l)] += amt
	}
	return out
}

// assertBalanced checks debits == credits — the invariant wallet.Post enforces before any write.
func assertBalanced(t *testing.T, lines []wallet.Entry) {
	t.Helper()
	var debit, credit int64
	for _, l := range lines {
		if l.Amount.Amount() <= 0 {
			t.Fatalf("non-positive line amount %d in %+v", l.Amount.Amount(), l)
		}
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

var biz = uuid.MustParse("11111111-1111-1111-1111-111111111111")

// settleLines is the settlement sweep a card sale's net goes through before it's refundable: the
// worker moves it pending → available (sprint 015 §8). In the real flow a refund can only reach money
// that has cleared, so the capture→refund round-trip for a CARD sale includes this step. (Cash lands
// straight in available, so it needs none.)
func settleLines(businessID uuid.UUID, netMinor int64, cur money.Currency) []wallet.Entry {
	b := wallet.Business(businessID)
	return []wallet.Entry{
		wallet.Debit(b, wallet.KindPending, money.New(netMinor, cur)),
		wallet.Credit(b, wallet.KindAvailable, money.New(netMinor, cur)),
	}
}

// ---- the core invariant: capture + full refund nets to ZERO on every wallet ----

func TestCardCaptureFullRefundRoundTripsToZero(t *testing.T) {
	const cur = money.NGN
	// gross includes vat; we try a spread of (gross, vat) incl. tiny amounts where fee/vat truncate.
	cases := []struct{ gross, vat int64 }{
		{250000, 17857}, {100000, 7500}, {1000000, 75000}, {1, 0}, {33, 0}, {999, 0}, {1234567, 92592}, {100, 7},
	}
	for _, c := range cases {
		cap := captureLines(biz, "card", money.New(c.gross, cur), money.New(c.vat, cur))
		if len(cap) == 0 { // ₦0 order posts nothing
			continue
		}
		assertBalanced(t, cap)

		// The card net clears pending → available before it can be refunded (the real lifecycle).
		fee := feeOn(c.gross)
		netMinor := c.gross - fee - c.vat
		settle := settleLines(biz, netMinor, cur)
		assertBalanced(t, settle)

		ref, _, _ := refundLines(biz, cur, c.gross, c.vat, 0, c.gross) // full refund, nothing before
		assertBalanced(t, ref)

		net := signedByWallet(cap)
		for _, more := range [][]wallet.Entry{settle, ref} {
			for k, d := range signedByWallet(more) {
				net[k] += d
			}
		}
		for k, residue := range net {
			if residue != 0 {
				t.Fatalf("gross=%d vat=%d: wallet %+v left with residue %d after capture+settle+full refund", c.gross, c.vat, k, residue)
			}
		}
	}
}

// Cash capture + full refund: the business available + Servd fee_revenue + Servd tax_held round-trip to
// zero (cash vs external differ between the two posts, which is expected — only the fee/vat/net-bearing
// wallets must cancel).
func TestCashCaptureFullRefundRoundTripsToZero(t *testing.T) {
	const cur = money.NGN
	const gross, vat = int64(250000), int64(17857)
	cap := captureLines(biz, "cash", money.New(gross, cur), money.New(vat, cur))
	ref, _, _ := refundLines(biz, cur, gross, vat, 0, gross)

	net := signedByWallet(cap)
	for k, d := range signedByWallet(ref) {
		net[k] += d
	}
	mustZero := []walletKey{
		{wallet.OwnerBusiness, biz, wallet.KindAvailable},
		{wallet.OwnerPlatform, uuid.Nil, wallet.KindFeeRevenue},
		{wallet.OwnerPlatform, uuid.Nil, wallet.KindTaxHeld},
	}
	for _, k := range mustZero {
		if net[k] != 0 {
			t.Fatalf("wallet %+v residue %d after cash capture + full refund", k, net[k])
		}
	}
}

// Partial refunds that sum to the full gross must also net to zero on the fee/vat/net-bearing wallets,
// even though each partial computes its fee + vat slice independently and the completing refund trues
// the remainder up.
func TestPartialRefundsSumToFullRoundTrip(t *testing.T) {
	const cur = money.NGN
	const gross, vat = int64(250000), int64(17857)
	cap := captureLines(biz, "card", money.New(gross, cur), money.New(vat, cur))
	net := signedByWallet(cap)
	// clear the net to available first (the real lifecycle), then refund it in partials.
	netMinor := gross - feeOn(gross) - vat
	for k, d := range signedByWallet(settleLines(biz, netMinor, cur)) {
		net[k] += d
	}

	var prior int64
	for _, amt := range []int64{100000, 70000, 80000} { // sum to gross
		ref, _, _ := refundLines(biz, cur, gross, vat, prior, amt)
		assertBalanced(t, ref)
		for k, d := range signedByWallet(ref) {
			net[k] += d
		}
		prior += amt
	}
	for _, k := range []walletKey{
		{wallet.OwnerBusiness, biz, wallet.KindPending},
		{wallet.OwnerBusiness, biz, wallet.KindAvailable},
		{wallet.OwnerPlatform, uuid.Nil, wallet.KindFeeRevenue},
		{wallet.OwnerPlatform, uuid.Nil, wallet.KindTaxHeld},
		{wallet.OwnerPlatform, uuid.Nil, wallet.KindExternal},
	} {
		if net[k] != 0 {
			t.Fatalf("wallet %+v residue %d after capture + partial refunds summing to gross", k, net[k])
		}
	}
}

// Every capture/refund line must be strictly positive (the ledger rejects a 0 line). A tiny order whose
// fee + vat truncate to 0 must still produce only positive lines.
func TestNoZeroOrNegativeLines(t *testing.T) {
	const cur = money.NGN
	for _, c := range []struct{ gross, vat int64 }{{1, 0}, {2, 0}, {33, 0}, {100, 7}, {999, 50}, {250000, 17857}} {
		for _, src := range []string{"card", "cash"} {
			for _, l := range captureLines(biz, src, money.New(c.gross, cur), money.New(c.vat, cur)) {
				if l.Amount.Amount() <= 0 {
					t.Fatalf("capture %s gross=%d produced non-positive line %+v", src, c.gross, l)
				}
			}
		}
		for _, l := range mustLines(refundLines(biz, cur, c.gross, c.vat, 0, c.gross)) {
			if l.Amount.Amount() <= 0 {
				t.Fatalf("refund gross=%d produced non-positive line %+v", c.gross, l)
			}
		}
	}
}

func mustLines(lines []wallet.Entry, _ int64, _ int64) []wallet.Entry { return lines }

// A card capture must land the restaurant's net in PENDING (not available) and put Servd's fee + VAT in
// the platform wallets — the whole point of the rewrite.
func TestCardCaptureLandsNetInPendingAndSplitsServd(t *testing.T) {
	const cur = money.NGN
	const gross, vat = int64(1000000), int64(75000)
	lines := captureLines(biz, "card", money.New(gross, cur), money.New(vat, cur))
	by := map[walletKey]int64{}
	for _, l := range lines {
		s := l.Amount.Amount()
		if l.Direction == "debit" {
			s = -s
		}
		by[keyOf(l)] += s // credit = +present
	}
	fee := feeOn(gross)
	net := gross - fee - vat
	if got := by[walletKey{wallet.OwnerBusiness, biz, wallet.KindPending}]; got != net {
		t.Fatalf("business pending credited %d, want net %d", got, net)
	}
	if got := by[walletKey{wallet.OwnerBusiness, biz, wallet.KindAvailable}]; got != 0 {
		t.Fatalf("business available should be UNTOUCHED by a card capture, got %d", got)
	}
	if got := by[walletKey{wallet.OwnerPlatform, uuid.Nil, wallet.KindFeeRevenue}]; got != fee {
		t.Fatalf("platform fee_revenue credited %d, want fee %d", got, fee)
	}
	if got := by[walletKey{wallet.OwnerPlatform, uuid.Nil, wallet.KindTaxHeld}]; got != vat {
		t.Fatalf("platform tax_held credited %d, want vat %d", got, vat)
	}
}

// A TRANSFER capture clears through the provider mirror like a card, but its net lands straight in
// AVAILABLE (clearing window 0, RFC §5a) — NOT pending — because a bank transfer is already in Servd's
// account on clear. Holding transfer funds in pending would wrongly make them un-withdrawable for a day.
func TestTransferCaptureLandsNetInAvailableNotPending(t *testing.T) {
	const cur = money.NGN
	const gross, vat = int64(1000000), int64(75000)
	lines := captureLines(biz, MethodTransfer, money.New(gross, cur), money.New(vat, cur))
	by := map[walletKey]int64{}
	for _, l := range lines {
		s := l.Amount.Amount()
		if l.Direction == "debit" {
			s = -s
		}
		by[keyOf(l)] += s
	}
	fee := feeOn(gross)
	net := gross - fee - vat
	if got := by[walletKey{wallet.OwnerBusiness, biz, wallet.KindAvailable}]; got != net {
		t.Fatalf("business available credited %d, want net %d (transfer clears on arrival)", got, net)
	}
	if got := by[walletKey{wallet.OwnerBusiness, biz, wallet.KindPending}]; got != 0 {
		t.Fatalf("business pending should be UNTOUCHED by a transfer capture, got %d", got)
	}
	// still clears through the PSP mirror (provider_clearing nets to zero), and splits Servd's cut.
	if got := by[walletKey{wallet.OwnerPlatform, uuid.Nil, wallet.KindProviderClearing}]; got != 0 {
		t.Fatalf("provider_clearing should net to 0 (mirror), got %d", got)
	}
	if got := by[walletKey{wallet.OwnerPlatform, uuid.Nil, wallet.KindFeeRevenue}]; got != fee {
		t.Fatalf("platform fee_revenue credited %d, want fee %d", got, fee)
	}
	if got := by[walletKey{wallet.OwnerPlatform, uuid.Nil, wallet.KindTaxHeld}]; got != vat {
		t.Fatalf("platform tax_held credited %d, want vat %d", got, vat)
	}
}

package payment

import (
	"testing"

	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// A card refund before the clearing sweep debits the business PENDING wallet first (QA 2026-12-31: a freshly
// paid card/transfer-by-card refund used to try available, find 0 and fail with a 500).
func TestRefundLinesSplit_CardDrawsPendingThenAvailable(t *testing.T) {
	biz := uuid.New()
	cur := money.NGN
	sum := func(ls []wallet.Entry) (debit, credit int64) {
		for _, l := range ls {
			if l.Direction == "debit" {
				debit += l.Amount.Amount()
			} else {
				credit += l.Amount.Amount()
			}
		}
		return
	}
	byKind := func(ls []wallet.Entry, owner string, kind string) int64 {
		var n int64
		for _, l := range ls {
			if l.Kind == kind && l.Direction == "debit" {
				n += l.Amount.Amount()
			}
		}
		return n
	}
	// pending covers the whole net: nothing is taken from available
	lines, fee, vat, used := refundLinesSplit(biz, cur, 500000, 0, 0, 500000, 10_000_000)
	d, c := sum(lines)
	if d != c {
		t.Fatalf("unbalanced: debit %d credit %d", d, c)
	}
	net := 500000 - fee - vat
	if used != net || byKind(lines, "", wallet.KindPending) != net || byKind(lines, "", wallet.KindAvailable) != 0 {
		t.Fatalf("want all %d from pending, used=%d pending=%d available=%d", net, used, byKind(lines, "", wallet.KindPending), byKind(lines, "", wallet.KindAvailable))
	}
	// pending covers only part: the rest comes from available, still balanced
	lines, fee, vat, used = refundLinesSplit(biz, cur, 500000, 0, 0, 500000, 1000)
	d, c = sum(lines)
	net = 500000 - fee - vat
	if d != c || used != 1000 || byKind(lines, "", wallet.KindPending) != 1000 || byKind(lines, "", wallet.KindAvailable) != net-1000 {
		t.Fatalf("split wrong: d=%d c=%d used=%d pend=%d avail=%d net=%d", d, c, used, byKind(lines, "", wallet.KindPending), byKind(lines, "", wallet.KindAvailable), net)
	}
	// no pending budget reproduces the old behaviour (all available)
	lines, _, _, used = refundLinesSplit(biz, cur, 500000, 0, 0, 500000, 0)
	if used != 0 || byKind(lines, "", wallet.KindPending) != 0 {
		t.Fatalf("zero budget must not touch pending")
	}
}

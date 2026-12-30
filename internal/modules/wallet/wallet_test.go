package wallet

import (
	"errors"
	"testing"

	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

func m(minor int64) money.Money { return money.New(minor, money.NGN) }

// uuidFrom builds a deterministic test uuid from a small int.
func uuidFrom(n byte) uuid.UUID {
	var u uuid.UUID
	u[15] = n
	return u
}

func is(err, target error) bool { return errors.Is(err, target) }

// ---- the balance invariant (the one rule that keeps the books honest) ----

// A card sale spans TWO owners (business + platform) in one journal and must still balance.
func TestAssertBalanced_CrossOwnerSale(t *testing.T) {
	biz := Business(uuidFrom(1))
	spec := Spec{
		Kind: JKindOrderCapture, IdempotencyKey: "cap-1",
		Lines: []Entry{
			Debit(Platform(), KindExternal, m(1000000)),          // payer card in
			Credit(Platform(), KindProviderClearing, m(1000000)), // Servd holds it
			Debit(Platform(), KindProviderClearing, m(1000000)),  // …shares it out
			Credit(biz, KindPending, m(900000)),                  // restaurant net
			Credit(Platform(), KindFeeRevenue, m(30000)),         // Servd fee
			Credit(Platform(), KindTaxHeld, m(70000)),            // VAT
		},
	}
	if err := assertBalanced(spec); err != nil {
		t.Fatalf("cross-owner sale should balance, got %v", err)
	}
}

func TestAssertBalanced_RejectsUnbalanced(t *testing.T) {
	spec := Spec{Lines: []Entry{
		Debit(Platform(), KindExternal, m(1000)),
		Credit(Business(uuidFrom(1)), KindAvailable, m(999)),
	}}
	if err := assertBalanced(spec); err == nil || !is(err, ErrUnbalanced) {
		t.Fatalf("expected ErrUnbalanced, got %v", err)
	}
}

func TestAssertBalanced_RejectsSingleLine(t *testing.T) {
	spec := Spec{Lines: []Entry{Debit(Platform(), KindExternal, m(1000))}}
	if err := assertBalanced(spec); !is(err, ErrNoLines) {
		t.Fatalf("expected ErrNoLines, got %v", err)
	}
}

func TestAssertBalanced_RejectsCurrencyMix(t *testing.T) {
	spec := Spec{Lines: []Entry{
		Debit(Platform(), KindExternal, money.New(1000, money.NGN)),
		Credit(Business(uuidFrom(1)), KindAvailable, money.New(1000, money.Currency("USD"))),
	}}
	if err := assertBalanced(spec); !is(err, ErrCurrencyMix) {
		t.Fatalf("expected ErrCurrencyMix, got %v", err)
	}
}

func TestAssertBalanced_RejectsNonPositive(t *testing.T) {
	spec := Spec{Lines: []Entry{
		Debit(Platform(), KindExternal, m(0)),
		Credit(Business(uuidFrom(1)), KindAvailable, m(0)),
	}}
	if err := assertBalanced(spec); err == nil {
		t.Fatalf("expected a positive-amount error, got nil")
	}
}

func TestAssertBalanced_RejectsBadDirection(t *testing.T) {
	spec := Spec{Lines: []Entry{
		{Owner: Platform(), Kind: KindExternal, Direction: "sideways", Amount: m(100)},
		Credit(Business(uuidFrom(1)), KindAvailable, m(100)),
	}}
	if err := assertBalanced(spec); err == nil {
		t.Fatalf("expected a bad-direction error, got nil")
	}
}

// subscription (the fix) — a 2-line external→platform post must balance and touch NO business wallet.
func TestAssertBalanced_SubscriptionTouchesNoBusiness(t *testing.T) {
	spec := Spec{Kind: JKindSubscriptionCharge, IdempotencyKey: "sub-1", Lines: []Entry{
		Debit(Platform(), KindExternal, m(1500000)),
		Credit(Platform(), KindSubscriptionRevenue, m(1500000)),
	}}
	if err := assertBalanced(spec); err != nil {
		t.Fatalf("subscription should balance: %v", err)
	}
	for _, ln := range spec.Lines {
		if ln.Owner.Type == OwnerBusiness {
			t.Fatalf("subscription must not touch a business wallet, got %+v", ln)
		}
	}
}

// ---- account numbers (Luhn + band) ----

func TestAccountNo_LuhnRoundTrips(t *testing.T) {
	for _, seq := range []int64{1, 2, 42, 99999999, 7} {
		for _, band := range []string{"0", "1", "2", "9"} {
			no := AccountNo(band, seq)
			if len(no) != 10 {
				t.Fatalf("account no %q should be 10 digits", no)
			}
			if !Verify(no) {
				t.Fatalf("minted account no %q should Verify", no)
			}
			if Band(no) != band {
				t.Fatalf("band of %q = %q, want %q", no, Band(no), band)
			}
		}
	}
}

func TestVerify_RejectsBad(t *testing.T) {
	bad := []string{"", "123", "12345678901", "90000000X6", "9000000070" /*wrong check for seq7*/}
	for _, b := range bad {
		if Verify(b) {
			t.Fatalf("%q should not verify", b)
		}
	}
}

// The platform-wallet seeds baked into migration 000036 MUST pass Verify and match what the Go minter
// would produce — so the SQL seed, the SQL backfill and the Go minter can never drift (sprint 015 §6).
func TestSeedAccountNumbers_MatchMinter(t *testing.T) {
	seeds := map[int64]string{
		1: "9000000019", 2: "9000000027", 3: "9000000035", 4: "9000000043",
		5: "9000000050", 6: "9000000068", 7: "9000000076",
	}
	for seq, want := range seeds {
		got := AccountNo("9", seq)
		if got != want {
			t.Fatalf("seed seq %d: minter produced %q, migration seeded %q — THEY MUST MATCH", seq, got, want)
		}
		if !Verify(want) {
			t.Fatalf("seed %q does not pass Verify", want)
		}
	}
}

func TestBandFor(t *testing.T) {
	cases := []struct {
		ot, kind, want string
	}{
		{OwnerBusiness, KindAvailable, "1"},
		{OwnerBusiness, KindPending, "2"},
		{OwnerBusiness, KindCash, "0"},
		{OwnerPlatform, KindFeeRevenue, "9"},
		{OwnerPlatform, KindExternal, "9"},
		{OwnerBranch, KindAvailable, "3"},
	}
	for _, c := range cases {
		if got := bandFor(c.ot, c.kind); got != c.want {
			t.Fatalf("bandFor(%s,%s)=%s want %s", c.ot, c.kind, got, c.want)
		}
	}
}

// ---- scheme parsing ----

func TestScheme_AllowNegative(t *testing.T) {
	if !schemeBool(`{"allow_negative":true}`, "allow_negative") {
		t.Fatal("expected allow_negative true")
	}
	if schemeBool(`{}`, "allow_negative") || schemeBool(``, "allow_negative") || schemeBool(`not json`, "allow_negative") {
		t.Fatal("expected allow_negative false for empty/missing/bad scheme")
	}
}

func TestScheme_AutoPayoutRoundTrip(t *testing.T) {
	in := &AutoPayout{Enabled: true, Time: "06:00", AccountID: "acc-1", MinAmountMinor: 500000}
	s := MarshalScheme(nil, false, in)
	got := SchemeAutoPayout(s)
	if got == nil || !got.Enabled || got.Time != "06:00" || got.AccountID != "acc-1" || got.MinAmountMinor != 500000 {
		t.Fatalf("auto-payout round-trip failed: %s -> %+v", s, got)
	}
	if SchemeAutoPayout(`{}`) != nil {
		t.Fatal("absent auto_payout should be nil")
	}
}

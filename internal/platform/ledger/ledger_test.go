package ledger

import (
	"errors"
	"testing"

	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

func m(minor int64) money.Money { return money.New(minor, money.NGN) }

// A sale posts: debit receivable (what the payer owes), credit available (net), credit tax_held
// (VAT), credit platform_fee (our cut). It must balance.
func TestAssertBalanced_Sale(t *testing.T) {
	spec := Spec{
		BusinessID: uuid.New(), Kind: KindOrderCapture, IdempotencyKey: "cap-1",
		Lines: []Entry{
			Debit(AccountReceivable, m(322500)), // ₦3225.00 gross
			Credit(AccountAvailable, m(290250)), // net to the restaurant
			Credit(AccountTaxHeld, m(22500)),    // VAT held
			Credit(AccountPlatformFee, m(9750)), // our 3% cut
		},
	}
	if err := assertBalanced(spec); err != nil {
		t.Fatalf("expected balanced, got %v", err)
	}
}

func TestAssertBalanced_RejectsUnbalanced(t *testing.T) {
	spec := Spec{
		Lines: []Entry{Debit(AccountReceivable, m(1000)), Credit(AccountAvailable, m(999))},
	}
	if err := assertBalanced(spec); !errors.Is(err, ErrUnbalanced) {
		t.Fatalf("expected ErrUnbalanced, got %v", err)
	}
}

func TestAssertBalanced_RejectsSingleLine(t *testing.T) {
	spec := Spec{Lines: []Entry{Debit(AccountReceivable, m(1000))}}
	if err := assertBalanced(spec); !errors.Is(err, ErrNoLines) {
		t.Fatalf("expected ErrNoLines, got %v", err)
	}
}

func TestAssertBalanced_RejectsCurrencyMix(t *testing.T) {
	spec := Spec{Lines: []Entry{
		Debit(AccountReceivable, money.New(1000, money.NGN)),
		Credit(AccountAvailable, money.New(1000, money.Currency("USD"))),
	}}
	if err := assertBalanced(spec); !errors.Is(err, ErrCurrencyMix) {
		t.Fatalf("expected ErrCurrencyMix, got %v", err)
	}
}

func TestAssertBalanced_RejectsNonPositive(t *testing.T) {
	spec := Spec{Lines: []Entry{
		Debit(AccountReceivable, m(0)),
		Credit(AccountAvailable, m(0)),
	}}
	if err := assertBalanced(spec); err == nil {
		t.Fatalf("expected a positive-amount error, got nil")
	}
}

func TestAssertBalanced_RejectsBadDirection(t *testing.T) {
	spec := Spec{Lines: []Entry{
		{AccountKind: AccountReceivable, Direction: "sideways", Amount: m(100)},
		Credit(AccountAvailable, m(100)),
	}}
	if err := assertBalanced(spec); err == nil {
		t.Fatalf("expected a bad-direction error, got nil")
	}
}

// A refund reverses part of a sale: debit available back out, credit receivable. Balances.
func TestAssertBalanced_Refund(t *testing.T) {
	spec := Spec{
		Kind: KindRefund,
		Lines: []Entry{
			Debit(AccountAvailable, m(5000)),
			Credit(AccountReceivable, m(5000)),
		},
	}
	if err := assertBalanced(spec); err != nil {
		t.Fatalf("refund should balance, got %v", err)
	}
}

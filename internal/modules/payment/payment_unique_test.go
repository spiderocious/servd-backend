package payment

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Only the one-successful-payment-per-order index means "already paid". Another unique violation (a wallet
// created by a concurrent first payment, a payment ref) must not be reported to the cashier as already paid.
func TestOnlyTheOnePaymentPerOrderIndexMeansAlreadyPaid(t *testing.T) {
	yes := fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: "23505", ConstraintName: "uq_payment_one_successful_per_order"})
	if !isOnePaymentPerOrderViolation(yes) {
		t.Fatal("the one-successful-payment index must map to already-paid")
	}
	for _, c := range []string{"wallets_owner_kind_currency_key", "payments_ref_key", "uq_payment_provider_ref"} {
		if isOnePaymentPerOrderViolation(&pgconn.PgError{Code: "23505", ConstraintName: c}) {
			t.Fatalf("%s must not read as already paid", c)
		}
	}
	if isOnePaymentPerOrderViolation(errors.New("boom")) {
		t.Fatal("a non-pg error is not a violation")
	}
}

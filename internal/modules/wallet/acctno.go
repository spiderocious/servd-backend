package wallet

import (
	"fmt"
	"strings"
)

// servd_account_number (sprint 015 §6): a 10-digit handle on every wallet — P · SSSSSSSS · C.
// P = owner/kind band (bandFor), SSSSSSSS = an 8-digit running sequence, C = a mod-10 check digit.
// Internal-facing: admins fund a wallet or trace an issue by this number; guests never see it.
//
// The check digit MUST match the one baked into the platform-wallet seeds (migration 000036) and the
// one the SQL backfill computes (000037); a boot/seed test asserts the seeds pass Verify, so the three
// implementations can never drift.

// luhn returns the mod-10 check digit for a numeric string `body` (here the 9 digits band+seq), such
// that body+check passes the standard Luhn test. Doubling applies to digits at ODD positions counting
// from the right of the FINAL number (the check digit is position 0), i.e. positions 1,3,5,… among the
// 9 body digits — the convention the SQL seed used.
func luhn(body string) int {
	sum := 0
	n := len(body)
	for i := 0; i < n; i++ {
		d := int(body[n-1-i] - '0') // i-th digit from the right of body (i=0 is rightmost)
		pos := i + 1                // its position in the final number (check digit is pos 0)
		if pos%2 == 1 {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return (10 - (sum % 10)) % 10
}

// AccountNo assembles a 10-digit account number from a band digit and the 8-digit sequence.
func AccountNo(band string, seq int64) string {
	body := band + fmt.Sprintf("%08d", seq)
	return body + fmt.Sprintf("%d", luhn(body))
}

// Verify reports whether a 10-digit account number is well-formed: all digits, length 10, Luhn-valid.
func Verify(acctNo string) bool {
	acctNo = strings.TrimSpace(acctNo)
	if len(acctNo) != 10 {
		return false
	}
	for _, c := range acctNo {
		if c < '0' || c > '9' {
			return false
		}
	}
	body := acctNo[:9]
	check := int(acctNo[9] - '0')
	return luhn(body) == check
}

// Band returns the leading band digit of an account number (for display: "band 9 · platform").
func Band(acctNo string) string {
	if len(acctNo) == 0 {
		return ""
	}
	return acctNo[:1]
}

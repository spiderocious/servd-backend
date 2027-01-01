package server

import "testing"

func TestAuditLabelReadsLikeEnglish(t *testing.T) {
	cases := []struct{ method, route, label string }{
		{"POST", "/owner/taxes", "Created tax"},
		{"PATCH", "/owner/taxes/:id", "Updated tax"},
		{"DELETE", "/owner/taxes/:id", "Deleted tax"},
		{"POST", "/owner/tables/:id/pause", "Paused table"},
		{"POST", "/staff/orders/:id/void", "Cancelled order"},
		{"POST", "/staff/payments/refund", "Refunded payment"},
		{"PUT", "/owner/business/settings", "Changed restaurant settings"},
		{"POST", "/owner/staff", "Created staff"},
		{"POST", "/owner/payouts/:id/approve", "Approved payout"},
	}
	for _, c := range cases {
		if got, _ := auditLabel(c.method, c.route); got != c.label {
			t.Errorf("%s %s = %q, want %q", c.method, c.route, got, c.label)
		}
	}
}

package transactional

import (
	"regexp"
	"strings"
	"testing"
)

// sample delegates to the shared Sample fixtures (samples.go) so the golden tests and the screenshot
// harness render identical data.
func sample(kind string) any { return Sample(kind) }

var leftoverTag = regexp.MustCompile(`{{|}}`)
var emptyHref = regexp.MustCompile(`href="\s*"`)

// TestRenderAll renders every template with representative data and asserts: it renders, no template
// tag survives, nothing is an empty href, and both HTML + text are non-trivial. This is the go-live
// safety net — a template that references a field the data doesn't have fails here, not in an inbox.
func TestRenderAll(t *testing.T) {
	for _, name := range Names() {
		data := sample(name)
		if data == nil {
			t.Fatalf("no sample fixture for %q — add one", name)
		}
		r, err := Render(name, data)
		if err != nil {
			t.Fatalf("render %q: %v", name, err)
		}
		if r.Subject == "" {
			t.Errorf("%q: empty subject", name)
		}
		if leftoverTag.MatchString(r.HTML) {
			t.Errorf("%q: unresolved {{ }} left in HTML", name)
		}
		if leftoverTag.MatchString(r.Text) {
			t.Errorf("%q: unresolved {{ }} left in text", name)
		}
		if emptyHref.MatchString(r.HTML) {
			t.Errorf("%q: an empty href=\"\" in HTML (a link lost its URL)", name)
		}
		if len(r.HTML) < 500 {
			t.Errorf("%q: HTML suspiciously short (%d bytes)", name, len(r.HTML))
		}
		if len(strings.TrimSpace(r.Text)) < 80 {
			t.Errorf("%q: text suspiciously short", name)
		}
	}
}

// TestSubjectCount guards that every template stem has a Subject and a sample, and vice-versa.
func TestSubjectCount(t *testing.T) {
	if len(subjects) != 21 {
		t.Fatalf("expected 21 subjects, got %d", len(subjects))
	}
	for name := range subjects {
		if sample(name) == nil {
			t.Errorf("subject %q has no sample fixture", name)
		}
	}
}

// TestRenderEdgeCases pushes worst-case data through the variable-shape templates: empty optional
// fields, empty lists, very long names, non-Latin, big numbers. None may error or leave a tag.
func TestRenderEdgeCases(t *testing.T) {
	long := strings.Repeat("Mamma's Authentic Ofada & Ayamase Kitchen ", 3)
	c := Common{AssetBase: "https://getservd.io/email", SiteURL: "https://getservd.io", Name: long}

	cases := map[string]any{
		// guest receipt: a single item with no modifier, and a very long name
		"17-guest-receipt": GuestReceiptData{Common: Common{AssetBase: c.AssetBase, SiteURL: c.SiteURL}, RestaurantName: long, RestaurantInitials: "MA", TableLabel: "Table 128", OrderRef: "#999999", Total: "₦1,250,000", PaymentMethod: "card", PaidAt: "31 Dec, 11:59pm", Subtotal: "₦1,162,790", Vat: "₦87,210", VatRate: "7.5%", Items: []LineItem{{"1", long, "", "₦1,250,000"}}},
		// daily summary: empty top-items list must not break the ranked block
		"14-daily-summary": DailySummaryData{Common: c, RestaurantName: long, StatOrders: "0", StatRevenue: "₦0", StatAvgPrep: "—", SummaryDate: "Monday, 1 January", SummaryLine: "A quiet day — no orders yet.", ReportsURL: "https://x", TopItems: nil},
		// staff invite: a single permission, missing (empty) is fine
		"03-staff-invite": StaffInviteData{Common: Common{AssetBase: c.AssetBase, SiteURL: c.SiteURL, Name: "李四"}, RestaurantName: long, RestaurantInitials: "李", InvitedBy: long, Role: "Waiter", Email: "a@b.co", AcceptURL: "https://x", Permissions: []string{"Take orders at the table"}},
		// account created: non-Latin name
		"18-account-created": AccountCreatedData{Common: Common{AssetBase: c.AssetBase, SiteURL: c.SiteURL, Name: "Chukwuemeka"}, RestaurantName: " Wbreakfast  ", DashboardURL: "https://x"},
	}
	for name, data := range cases {
		r, err := Render(name, data)
		if err != nil {
			t.Fatalf("edge render %q: %v", name, err)
		}
		if leftoverTag.MatchString(r.HTML) {
			t.Errorf("edge %q: unresolved {{ }} in HTML", name)
		}
		if emptyHref.MatchString(r.HTML) {
			t.Errorf("edge %q: empty href", name)
		}
	}
}

package customer

import (
	"os"
	"regexp"
	"testing"
)

// The guard on each customer route must be the permission that names what the route does. Sprint 022 QA found
// them shifted by one (detail needed orders.view, orders needed notes.view, usual needed delete, and DELETE only
// needed view). The route manifest proves every route HAS a guard, not that it is the right one, so the
// expected pairing is pinned here.
func TestCustomerRoutesUseTheirOwnPermission(t *testing.T) {
	src, err := os.ReadFile("customer.routes.go")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		`GET ""`:                     "PermCustomerList",
		`GET "/:phone"`:              "PermCustomerView",
		`GET "/:phone/orders"`:       "PermCustomerOrdersView",
		`GET "/:phone/usual"`:        "PermCustomerUsualView",
		`GET "/:phone/notes"`:        "PermCustomerNotesView",
		`GET "/:phone/staff-notes"`:  "PermCustomerNotesView",
		`POST "/:phone/staff-notes"`: "PermCustomerNotesView",
		`DELETE "/:phone"`:           "PermCustomerDelete",
	}
	re := regexp.MustCompile(`owner\.(GET|POST|DELETE)\(("[^"]*"), cosmos\.Require\(catalogue\.(\w+)\)`)
	got := map[string]string{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		got[m[1]+" "+m[2]] = m[3]
	}
	for route, perm := range want {
		if got[route] != perm {
			t.Errorf("%s is guarded by %q, want %q", route, got[route], perm)
		}
	}
	if len(got) != len(want) {
		t.Errorf("found %d customer routes, expected %d (update this test when routes change)", len(got), len(want))
	}
}

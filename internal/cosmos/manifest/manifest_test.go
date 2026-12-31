package manifest

import (
	"os"
	"sort"
	"strings"
	"testing"
)

// roots to scan, relative to this package directory.
var roots = []string{"../../modules", "../../server"}

func TestEveryRouteIsDeclaredOrBaselined(t *testing.T) {
	routes, err := Scan(roots...)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(routes) < 100 {
		t.Fatalf("scan found only %d routes; the scanner is broken or the roots moved", len(routes))
	}
	baseline, err := LoadBaseline("baseline.txt")
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	var newUndeclared, staleBaseline []string
	current := map[string]bool{}
	for _, r := range routes {
		current[r.Key] = true
		switch {
		case !r.Declared && !baseline[r.Key]:
			newUndeclared = append(newUndeclared, r.Key)
		case r.Declared && baseline[r.Key]:
			staleBaseline = append(staleBaseline, r.Key)
		}
	}
	for k := range baseline {
		if !current[k] {
			staleBaseline = append(staleBaseline, k+"   (route no longer exists)")
		}
	}
	sort.Strings(newUndeclared)
	sort.Strings(staleBaseline)
	if len(newUndeclared) > 0 {
		t.Errorf("%d route(s) have no Cosmos declaration (cosmos.Require / Public / Self / Capability) and are not in baseline.txt:\n  %s",
			len(newUndeclared), strings.Join(newUndeclared, "\n  "))
	}
	if len(staleBaseline) > 0 {
		t.Errorf("%d baseline entr(ies) are now declared or gone; delete them from baseline.txt so the list only shrinks:\n  %s",
			len(staleBaseline), strings.Join(staleBaseline, "\n  "))
	}
}

// UPDATE_MANIFEST_BASELINE=1 go test ./internal/cosmos/manifest -run Baseline regenerates baseline.txt from
// the routes that are undeclared right now. Use it ONCE at the start of the migration; afterwards the list
// may only shrink.
func TestWriteBaselineWhenAsked(t *testing.T) {
	if os.Getenv("UPDATE_MANIFEST_BASELINE") == "" {
		t.Skip("set UPDATE_MANIFEST_BASELINE=1 to regenerate baseline.txt")
	}
	routes, err := Scan(roots...)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("# Routes not yet migrated to a Cosmos declaration (sprint 022 stage 1). This list may only shrink.\n")
	for _, r := range routes {
		if !r.Declared {
			b.WriteString(r.Key + "\n")
		}
	}
	if err := os.WriteFile("baseline.txt", []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCosmosRunsAfterTheAuthenticator(t *testing.T) {
	bad, err := OrderViolations(roots...)
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Fatalf("these routes declare a Cosmos guard BEFORE the authenticator (everyone would get 401):\n%s", strings.Join(bad, "\n"))
	}
}

func TestOrderCheckCatchesAGuardPlacedBeforeAuth(t *testing.T) {
	dir := t.TempDir()
	src := "package x\nfunc f(r R, m M) {\n r.GET(\"/bad\", cosmos.Require(p), m.auth, h)\n r.GET(\"/good\", m.auth, cosmos.Require(p), h)\n}\n"
	if err := os.WriteFile(dir+"/r.go", []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	bad, err := OrderViolations(dir)
	if err != nil || len(bad) != 1 || !strings.HasSuffix(bad[0], ":3") {
		t.Fatalf("want exactly the /bad route flagged, got %v %v", bad, err)
	}
}

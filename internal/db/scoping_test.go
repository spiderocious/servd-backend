package db_test

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Tenant-scoping ratchet (sprint 022): every query that touches a table holding another restaurant's data
// must filter by business_id, or be on scoping_baseline.txt (queries reviewed as system/worker/token-keyed
// work, or still waiting for review). A NEW unscoped query fails this test; the baseline may only shrink.
// Regenerate with: UPDATE_SCOPING_BASELINE=1 go test ./internal/db -run TestWriteScopingBaseline
const migrationsDir = "../platform/migrate/migrations"

var (
	reCreate = regexp.MustCompile(`(?s)CREATE TABLE (?:IF NOT EXISTS )?(\w+)\s*\((.*?)\n\);`)
	reAlter  = regexp.MustCompile(`ALTER TABLE (\w+)\s+ADD COLUMN (?:IF NOT EXISTS )?business_id`)
	reName   = regexp.MustCompile(`^-- name: (\w+) :\w+`)
	reTable  = regexp.MustCompile(`(?i)(?:FROM|UPDATE|DELETE FROM|JOIN|INTO)\s+(\w+)`)
	reComm   = regexp.MustCompile(`--[^\n]*`)
)

func tenantTables(t *testing.T) map[string]bool {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(migrationsDir, "*.up.sql"))
	out := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range reCreate.FindAllStringSubmatch(string(b), -1) {
			if strings.Contains(m[2], "business_id") {
				out[m[1]] = true
			}
		}
		for _, m := range reAlter.FindAllStringSubmatch(string(b), -1) {
			out[m[1]] = true
		}
	}
	return out
}

func unscoped(t *testing.T) []string {
	t.Helper()
	tables := tenantTables(t)
	files, _ := filepath.Glob("queries/*.sql")
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, blk := range strings.Split("\n"+string(b), "\n-- name: ")[1:] {
			blk = "-- name: " + blk
			m := reName.FindStringSubmatch(blk)
			if m == nil {
				continue
			}
			body := reComm.ReplaceAllString(blk, "")
			touches := false
			for _, tm := range reTable.FindAllStringSubmatch(body, -1) {
				if tables[strings.ToLower(tm[1])] {
					touches = true
				}
			}
			if touches && !strings.Contains(body, "business_id") {
				out = append(out, filepath.Base(f)+":"+m[1])
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestWriteScopingBaseline(t *testing.T) {
	if os.Getenv("UPDATE_SCOPING_BASELINE") == "" {
		t.Skip("set UPDATE_SCOPING_BASELINE=1 to rewrite")
	}
	lines := append([]string{"# Queries on tenant tables without a business_id filter, reviewed or awaiting review (sprint 022). May only shrink."}, unscoped(t)...)
	if err := os.WriteFile("scoping_baseline.txt", []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestQueriesAreTenantScoped(t *testing.T) {
	f, err := os.Open("scoping_baseline.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	base := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" && !strings.HasPrefix(l, "#") {
			base[l] = true
		}
	}
	now := map[string]bool{}
	for _, q := range unscoped(t) {
		now[q] = true
		if !base[q] {
			t.Errorf("query %s touches a tenant table without filtering by business_id. Scope it, or review it and add it to scoping_baseline.txt", q)
		}
	}
	for q := range base {
		if !now[q] {
			t.Errorf("%s is now scoped (or gone): remove it from scoping_baseline.txt so the list only shrinks", q)
		}
	}
}

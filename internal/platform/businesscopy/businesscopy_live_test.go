package businesscopy

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestLiveCopy exercises the deep-copy against the REAL dev DB (no mocks). It copies menu + tables from a
// source business into a fresh throwaway target and asserts the row counts match, then cleans up. Run with
// COPY_SOURCE=<business uuid> set (a business that has menu groups + tables). Skipped otherwise.
func TestLiveCopy(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	srcStr := os.Getenv("COPY_SOURCE")
	if dsn == "" || srcStr == "" {
		t.Skip("set DATABASE_URL and COPY_SOURCE to run the live copy test")
	}
	src := uuid.MustParse(srcStr)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer pool.Close()

	// Create a throwaway target business + a default branch.
	tgt := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO businesses (id, name, slug, status, timezone, currency) VALUES ($1,$2,$3,'active','Africa/Lagos','NGN')`,
		tgt, "COPYTEST "+tgt.String()[:8], "copytest-"+tgt.String()[:8]); err != nil {
		t.Fatalf("create target: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO branches (business_id, name, is_default, status) VALUES ($1,'Main',true,'active')`, tgt); err != nil {
		t.Fatalf("create target branch: %v", err)
	}
	defer func() {
		// Clean up (CASCADE removes copied menu/tables/branch).
		_, _ = pool.Exec(ctx, `DELETE FROM businesses WHERE id=$1`, tgt)
	}()

	cnt := func(table, biz string) int {
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE business_id=$1", biz).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}

	c := New(pool)
	if err := c.Copy(ctx, Request{SourceBusinessID: src, TargetBusinessID: tgt, CopyMenu: true, CopyTables: true}); err != nil {
		t.Fatalf("copy: %v", err)
	}

	for _, table := range []string{"menu_groups", "categories", "variation_sets", "side_sets", "items", "areas", "tables"} {
		s, g := cnt(table, src.String()), cnt(table, tgt.String())
		if s != g {
			t.Errorf("%s: source has %d, target got %d (want equal)", table, s, g)
		} else {
			t.Logf("%s: %d copied ✓", table, g)
		}
	}
	// Idempotency: a second copy must NOT double.
	if err := c.Copy(ctx, Request{SourceBusinessID: src, TargetBusinessID: tgt, CopyMenu: true, CopyTables: true}); err != nil {
		t.Fatalf("second copy: %v", err)
	}
	if g := cnt("items", tgt.String()); g != cnt("items", src.String()) {
		t.Errorf("idempotency: items doubled to %d", g)
	}
}

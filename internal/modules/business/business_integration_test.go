//go:build integration

package business

import (
	"context"
	"testing"

	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

// TestIntegration_SoftDelete_RealDB proves the gap-c soft-delete query runs on a real Postgres with
// migrations 000019/000020 applied: the status flips to 'deleted' (the 3-value CHECK accepts it), the
// reason persists, a second delete is a no-op (0 rows), and RevokeBusinessSessions executes.
func TestIntegration_SoftDelete_RealDB(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	repo := NewRepo(h.Pool)

	// Seed a business directly (this test is about the delete query, not provisioning).
	var bizID uuid.UUID
	if err := h.Pool.QueryRow(ctx,
		`INSERT INTO businesses (name, slug) VALUES ($1,$2) RETURNING id`,
		"Delete Me Diner", "delete-me-"+uuid.NewString()[:8]).Scan(&bizID); err != nil {
		t.Fatalf("seed business: %v", err)
	}

	reason := "owner closing down"
	n, err := repo.SoftDelete(ctx, bizID, &reason)
	if err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	if n != 1 {
		t.Fatalf("want 1 row affected, got %d", n)
	}

	var status string
	var storedReason *string
	if err := h.Pool.QueryRow(ctx, `SELECT status, deleted_reason FROM businesses WHERE id=$1`, bizID).Scan(&status, &storedReason); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if status != "deleted" {
		t.Fatalf("status = %q, want deleted", status)
	}
	if storedReason == nil || *storedReason != reason {
		t.Fatalf("reason not persisted: %v", storedReason)
	}

	// second delete → no-op (already deleted)
	n2, err := repo.SoftDelete(ctx, bizID, &reason)
	if err != nil {
		t.Fatalf("second soft delete: %v", err)
	}
	if n2 != 0 {
		t.Fatalf("second delete should affect 0 rows, got %d", n2)
	}

	// session revoke query executes (no sessions for this seeded biz, but the query must run clean)
	if err := repo.RevokeBusinessSessions(ctx, bizID); err != nil {
		t.Fatalf("revoke sessions: %v", err)
	}
}

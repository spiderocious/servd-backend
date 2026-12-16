//go:build integration

// Table + QR integration tests prove the owner table lifecycle and the guest scan against a live
// Postgres: create mints a QR token, the QR short-link resolves, a guest scan on that token records
// a row, scans-today counts it, pause/resume flips status, menu-group assignment persists, and
// delete cascades the token + scans. Behind the `integration` tag.
package table

import (
	"context"
	"testing"

	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

type seeded struct{ biz, branch, group uuid.UUID }

func seed(t *testing.T, h *testinfra.Harness) seeded {
	t.Helper()
	ctx := context.Background()
	var s seeded
	scan := func(dst *uuid.UUID, q string, args ...any) {
		if err := h.Pool.QueryRow(ctx, q, args...).Scan(dst); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	scan(&s.biz, `INSERT INTO businesses (name, slug) VALUES ('Tbl Diner','tbl-diner') RETURNING id`)
	scan(&s.branch, `INSERT INTO branches (business_id, name, is_default) VALUES ($1,'Main',true) RETURNING id`, s.biz)
	scan(&s.group, `INSERT INTO menu_groups (business_id, branch_id, name, live) VALUES ($1,$2,'All day',true) RETURNING id`, s.biz, s.branch)
	return s
}

func liveService(h *testinfra.Harness) *service {
	return NewService(NewRepo(h.Pool), "https://getservd.io")
}

func TestIntegration_CreateTable_MintsResolvableToken(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	s := seed(t, h)
	svc := liveService(h)

	res := svc.Create(ctx, s.biz, CreateTableReq{BranchID: s.branch.String(), Label: "T1", Seats: 4})
	if !res.IsOk() {
		t.Fatalf("create: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	tableID := uuid.MustParse(res.Value().ID)

	// QR returns a token that resolves back to this table
	qr := svc.QR(ctx, s.biz, tableID)
	if !qr.IsOk() {
		t.Fatalf("qr: %s", qr.Failure().Code.Identity)
	}
	tok := qr.Value().Token
	if tok == "" {
		t.Fatal("empty token")
	}
	var gotTable uuid.UUID
	if err := h.Pool.QueryRow(ctx, `SELECT table_id FROM table_tokens WHERE token=$1 AND active=true`, tok).Scan(&gotTable); err != nil {
		t.Fatalf("resolve token: %v", err)
	}
	if gotTable != tableID {
		t.Fatalf("token resolves to %s, want %s", gotTable, tableID)
	}
}

func TestIntegration_Scan_RecordsAndCounts(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	s := seed(t, h)
	svc := liveService(h)

	created := svc.Create(ctx, s.biz, CreateTableReq{BranchID: s.branch.String(), Label: "T2", Seats: 2})
	tableID := uuid.MustParse(created.Value().ID)
	tok := svc.QR(ctx, s.biz, tableID).Value().Token

	// two guest scans on the token
	if r := svc.RecordScan(ctx, tok, "Mozilla/5.0 (iPhone)"); !r.IsOk() {
		t.Fatalf("scan 1: %s", r.Failure().Code.Identity)
	}
	if r := svc.RecordScan(ctx, tok, "Mozilla/5.0 (Linux; Android 14)"); !r.IsOk() {
		t.Fatalf("scan 2: %s", r.Failure().Code.Identity)
	}
	// an unknown token is a silent no-op
	if r := svc.RecordScan(ctx, "t_nope", "x"); !r.IsOk() {
		t.Fatalf("unknown scan should ack: %s", r.Failure().Code.Identity)
	}

	cnt := svc.ScansToday(ctx, s.biz, tableID)
	if !cnt.IsOk() || cnt.Value().Count != 2 {
		t.Fatalf("scans today = %d (ok=%v), want 2", cnt.Value().Count, cnt.IsOk())
	}
	// the stored ua_class is coarse (ios/android), no raw UA
	var iosCount int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM table_scans WHERE table_id=$1 AND ua_class='ios'`, tableID).Scan(&iosCount)
	if iosCount != 1 {
		t.Fatalf("ios scans = %d, want 1", iosCount)
	}
}

func TestIntegration_PauseResumeAndMenuGroups(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	s := seed(t, h)
	svc := liveService(h)

	created := svc.Create(ctx, s.biz, CreateTableReq{BranchID: s.branch.String(), Label: "T3"})
	tableID := uuid.MustParse(created.Value().ID)

	if r := svc.Pause(ctx, s.biz, tableID); !r.IsOk() {
		t.Fatalf("pause: %s", r.Failure().Code.Identity)
	}
	var status string
	h.Pool.QueryRow(ctx, `SELECT status FROM tables WHERE id=$1`, tableID).Scan(&status)
	if status != StatusPaused {
		t.Fatalf("status=%s want paused", status)
	}
	if r := svc.Resume(ctx, s.biz, tableID); !r.IsOk() {
		t.Fatalf("resume: %s", r.Failure().Code.Identity)
	}

	// assign the seeded menu group to the table
	if r := svc.SetMenuGroups(ctx, s.biz, tableID, SetMenuGroupsReq{MenuGroupIDs: []string{s.group.String()}}); !r.IsOk() {
		t.Fatalf("set menu groups: %s", r.Failure().Code.Identity)
	}
	var assigned int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM menu_group_tables WHERE table_id=$1`, tableID).Scan(&assigned)
	if assigned != 1 {
		t.Fatalf("assigned groups = %d, want 1", assigned)
	}
}

func TestIntegration_Delete_CascadesTokenAndScans(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	s := seed(t, h)
	svc := liveService(h)

	created := svc.Create(ctx, s.biz, CreateTableReq{BranchID: s.branch.String(), Label: "T4"})
	tableID := uuid.MustParse(created.Value().ID)
	tok := svc.QR(ctx, s.biz, tableID).Value().Token
	svc.RecordScan(ctx, tok, "x")

	if r := svc.Delete(ctx, s.biz, tableID); !r.IsOk() {
		t.Fatalf("delete: %s", r.Failure().Code.Identity)
	}
	var tables, tokens, scans int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM tables WHERE id=$1`, tableID).Scan(&tables)
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM table_tokens WHERE table_id=$1`, tableID).Scan(&tokens)
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM table_scans WHERE table_id=$1`, tableID).Scan(&scans)
	if tables != 0 || tokens != 0 || scans != 0 {
		t.Fatalf("after delete tables=%d tokens=%d scans=%d, want 0/0/0", tables, tokens, scans)
	}
}

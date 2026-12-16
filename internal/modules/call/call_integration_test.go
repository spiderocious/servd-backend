//go:build integration

// Call integration tests exercise the real call path against a live Postgres: guest create (with
// the one-active-guest-call-per-table partial unique index + the 2-min throttle), first-wins accept,
// pass/done, and the outbox events. Behind the `integration` tag.
package call

import (
	"context"
	"testing"

	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

type liveTokens struct{ scope GuestScope }

func (t liveTokens) Resolve(_ context.Context, _ string) (GuestScope, bool) { return t.scope, true }

type seeded struct {
	biz, branch, area, table, reason, waiter1, waiter2 uuid.UUID
}

func seed(t *testing.T, h *testinfra.Harness) seeded {
	t.Helper()
	ctx := context.Background()
	var s seeded
	scan := func(dst *uuid.UUID, q string, args ...any) {
		if err := h.Pool.QueryRow(ctx, q, args...).Scan(dst); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	scan(&s.biz, `INSERT INTO businesses (name, slug) VALUES ('Call Diner','call-diner') RETURNING id`)
	scan(&s.branch, `INSERT INTO branches (business_id, name, is_default) VALUES ($1,'Main',true) RETURNING id`, s.biz)
	scan(&s.area, `INSERT INTO areas (business_id, branch_id, name) VALUES ($1,$2,'Terrace') RETURNING id`, s.biz, s.branch)
	scan(&s.table, `INSERT INTO tables (business_id, branch_id, area_id, label) VALUES ($1,$2,$3,'T1') RETURNING id`, s.biz, s.branch, s.area)
	scan(&s.reason, `INSERT INTO call_reasons (business_id, label, active) VALUES ($1,'Order more',true) RETURNING id`, s.biz)
	scan(&s.waiter1, `INSERT INTO users (business_id, name) VALUES ($1,'Waiter One') RETURNING id`, s.biz)
	scan(&s.waiter2, `INSERT INTO users (business_id, name) VALUES ($1,'Waiter Two') RETURNING id`, s.biz)
	return s
}

func liveService(h *testinfra.Harness, s seeded) *service {
	scope := GuestScope{BusinessID: s.biz, BranchID: s.branch, TableID: s.table, AreaID: &s.area}
	return NewService(NewRepo(h.Pool), liveTokens{scope: scope}, nil)
}

func TestIntegration_GuestCall_WritesRowAndEvent(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h, s)
	ctx := context.Background()

	rid := s.reason.String()
	res := svc.CreateGuestCall(ctx, "QR", CreateCallReq{ReasonID: &rid})
	if !res.IsOk() {
		t.Fatalf("create failed: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	var status, src string
	var areaOK bool
	if err := h.Pool.QueryRow(ctx, `SELECT status, source, area_id IS NOT NULL FROM calls WHERE id=$1`, res.Value().ID).Scan(&status, &src, &areaOK); err != nil {
		t.Fatalf("call row missing: %v", err)
	}
	if status != StatusWaiting || src != SourceGuest || !areaOK {
		t.Fatalf("row wrong: status=%s source=%s area=%v", status, src, areaOK)
	}
	var evCount int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE kind=$1`, EventCallCreated).Scan(&evCount)
	if evCount != 1 {
		t.Fatalf("outbox call.created=%d want 1", evCount)
	}
}

func TestIntegration_GuestCall_ThrottledByUniqueIndex(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h, s)
	ctx := context.Background()

	if r := svc.CreateGuestCall(ctx, "QR", CreateCallReq{}); !r.IsOk() {
		t.Fatalf("first call failed: %s", r.Failure().Code.Identity)
	}
	// second immediate guest call → throttled by the service's 2-min check.
	r2 := svc.CreateGuestCall(ctx, "QR", CreateCallReq{})
	if r2.IsOk() || r2.Failure().Code.Identity != CodeThrottled.Identity {
		t.Fatalf("expected throttled, got %+v", r2)
	}
}

func TestIntegration_Accept_FirstWins_SecondLoses(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h, s)
	ctx := context.Background()

	created := svc.CreateGuestCall(ctx, "QR", CreateCallReq{})
	id, _ := uuid.Parse(created.Value().ID)

	first := svc.AcceptCall(ctx, s.biz, s.waiter1, id)
	if !first.IsOk() {
		t.Fatalf("first accept failed: %s", first.Failure().Code.Identity)
	}
	second := svc.AcceptCall(ctx, s.biz, s.waiter2, id)
	if second.IsOk() || second.Failure().Code.Identity != CodeAlreadyTaken.Identity {
		t.Fatalf("expected already-taken, got %+v", second)
	}
	// done sets response time.
	done := svc.DoneCall(ctx, s.biz, id)
	if !done.IsOk() || done.Value().ResponseSeconds == nil {
		t.Fatalf("done/response-time failed: %+v", done)
	}
}

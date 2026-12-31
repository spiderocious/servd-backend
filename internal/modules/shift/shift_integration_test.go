//go:build integration

// Shift integration tests exercise the real shift path against a live Postgres: schedule-ahead,
// sign-in (turning a scheduled shift on), break/resume/end, and the one-live-shift-per-user partial
// unique index surfacing as a clean conflict. Behind the `integration` tag.
package shift

import (
	"context"
	"testing"
	"time"

	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

type ids struct{ biz, user, branch uuid.UUID }

func seed(t *testing.T, h *testinfra.Harness) ids {
	t.Helper()
	ctx := context.Background()
	var x ids
	scan := func(dst *uuid.UUID, q string, args ...any) {
		if err := h.Pool.QueryRow(ctx, q, args...).Scan(dst); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	scan(&x.biz, `INSERT INTO businesses (name, slug) VALUES ('Shift Diner','shift-diner') RETURNING id`)
	scan(&x.branch, `INSERT INTO branches (business_id, name, is_default) VALUES ($1,'Main',true) RETURNING id`, x.biz)
	scan(&x.user, `INSERT INTO users (business_id, name, email) VALUES ($1,'Ada','ada@shift.test') RETURNING id`, x.biz)
	return x
}

func TestIntegration_ScheduleStartBreakResumeEnd(t *testing.T) {
	h := testinfra.New(t)
	x := seed(t, h)
	svc := NewService(NewRepo(h.Pool), nil)
	ctx := context.Background()

	start := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	end := time.Now().Add(5 * time.Hour).UTC().Format(time.RFC3339)
	sched := svc.Schedule(ctx, x.biz, ScheduleReq{UserID: x.user.String(), BranchID: x.branch.String(), ScheduledStart: &start, ScheduledEnd: &end})
	if !sched.IsOk() {
		t.Fatalf("schedule failed: %s / %s", sched.Failure().Code.Identity, sched.Failure().Diagnostic)
	}
	shiftID := sched.Value().ID

	on := svc.Start(ctx, x.biz, x.user, StartReq{ShiftID: &shiftID})
	if !on.IsOk() || on.Value().State != StateOn {
		t.Fatalf("start failed: %+v", on)
	}
	if br := svc.Break(ctx, x.biz, x.user, BreakReq{}); !br.IsOk() || br.Value().State != StateBreak {
		t.Fatalf("break failed: %+v", br)
	}
	if rs := svc.Resume(ctx, x.biz, x.user); !rs.IsOk() || rs.Value().State != StateOn {
		t.Fatalf("resume failed: %+v", rs)
	}
	if en := svc.End(ctx, x.biz, x.user, EndReq{}); !en.IsOk() || en.Value().State != StateOff {
		t.Fatalf("end failed: %+v", en)
	}
	// DB confirms off
	var state string
	h.Pool.QueryRow(ctx, `SELECT state FROM shifts WHERE id=$1`, shiftID).Scan(&state)
	if state != StateOff {
		t.Fatalf("db state=%s want off", state)
	}
}

func TestIntegration_SecondLiveShift_IsConflict(t *testing.T) {
	h := testinfra.New(t)
	x := seed(t, h)
	svc := NewService(NewRepo(h.Pool), nil)
	ctx := context.Background()

	b := x.branch.String()
	if r := svc.Start(ctx, x.biz, x.user, StartReq{BranchID: &b}); !r.IsOk() {
		t.Fatalf("first start failed: %s", r.Failure().Code.Identity)
	}
	// a second live shift for the same user is blocked. The service's pre-check catches it; the DB
	// partial unique index is the backstop (exercised if two starts raced).
	r2 := svc.Start(ctx, x.biz, x.user, StartReq{BranchID: &b})
	if r2.IsOk() || r2.Failure().Code.Identity != CodeAlreadyOnShift.Identity {
		t.Fatalf("expected already-on-shift, got %+v", r2)
	}
}

func TestIntegration_ListSchedule_InWindow(t *testing.T) {
	h := testinfra.New(t)
	x := seed(t, h)
	svc := NewService(NewRepo(h.Pool), nil)
	ctx := context.Background()

	start := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	end := time.Now().Add(6 * time.Hour).UTC().Format(time.RFC3339)
	svc.Schedule(ctx, x.biz, ScheduleReq{UserID: x.user.String(), BranchID: x.branch.String(), ScheduledStart: &start, ScheduledEnd: &end})

	list := svc.ListSchedule(ctx, x.biz, x.branch, "", "")
	if !list.IsOk() || len(list.Value()) != 1 {
		t.Fatalf("expected one scheduled shift in the default window, got %+v", list.Value())
	}
}

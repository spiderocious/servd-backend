package identity

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"servd/backend/internal/cosmos/access"
)

type seatLimits struct{ waiters, kitchens int64 }

func (s seatLimits) LimitFor(_ context.Context, _ uuid.UUID, key string) (int64, error) {
	if key == "waiters" {
		return s.waiters, nil
	}
	return s.kitchens, nil
}

func TestSeats_NewHoldersBlockedAtTheLimit_ExistingKept(t *testing.T) {
	repo := newFakeRepo()
	svc := newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, _ := seedBizWithRole(t, svc, repo)
	ctx := context.Background()
	svc.seats = seatLimits{waiters: 1, kitchens: -1}

	role := svc.CreateRole(ctx, biz, RoleInput{Name: "Floor", Permissions: []string{"app.waiter.open", "order.view"}})
	if !role.IsOk() {
		t.Fatalf("create role: %v", role.Failure().Code.Identity)
	}
	first := svc.CreateStaff(ctx, biz, StaffInput{Name: "A", Email: "a@shop.com", RoleID: role.Value().ID})
	if !first.IsOk() {
		t.Fatalf("first waiter fits the plan: %v", first.Failure().Code.Identity)
	}
	second := svc.CreateStaff(ctx, biz, StaffInput{Name: "B", Email: "b@shop.com", RoleID: role.Value().ID})
	if second.IsOk() || second.Failure().Code.Identity != access.CodeSeatLimit.Identity {
		t.Fatalf("second waiter must hit the seat limit, got %+v", second)
	}
	// the plan shrinks to 0: the existing holder keeps their seat (they are not re-checked)...
	svc.seats = seatLimits{waiters: 0, kitchens: -1}
	again := svc.UpdateStaff(ctx, biz, mustUUID(t, first.Value().ID), StaffUpdateInput{Name: strPtr("A2")})
	if !again.IsOk() {
		t.Fatalf("an unrelated edit of an existing holder must not be blocked, got %v", again.Failure().Code.Identity)
	}
	// ...but a kitchen-only role is unlimited here, so it still works.
	k := svc.CreateRole(ctx, biz, RoleInput{Name: "Line", Permissions: []string{"app.kitchen.open"}})
	if c := svc.CreateStaff(ctx, biz, StaffInput{Name: "C", Email: "c@shop.com", RoleID: k.Value().ID}); !c.IsOk() {
		t.Fatalf("kitchen seat is unlimited, got %v", c.Failure().Code.Identity)
	}
}

func strPtr(s string) *string { return &s }

func mustUUID(t *testing.T, s string) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

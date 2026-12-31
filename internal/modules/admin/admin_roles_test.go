package admin

import (
	"context"
	"testing"

	"servd/backend/internal/platform/auth"
)

func seeded(t *testing.T) (*kit, Principal) {
	t.Helper()
	k := newKit()
	if err := k.svc.EnsureOperatorRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	return k, superPrincipal(seedAdmin(k, auth.AdminRoleSuper))
}

func TestOperatorRoles_SeededFromTemplates(t *testing.T) {
	k, _ := seeded(t)
	r := k.svc.ListRoles(context.Background())
	if !r.IsOk() || len(r.Value()) != 4 {
		t.Fatalf("want the 4 built-in operator roles, got %+v", r)
	}
}

func TestOperatorRoles_CreateEditReset(t *testing.T) {
	k, sup := seeded(t)
	ctx := context.Background()
	c := k.svc.CreateRole(ctx, OperatorRoleInput{Name: "Billing desk", Permissions: []string{"admin.money.overview", "admin.businesses.list", "invented.perm"}, Actor: &sup})
	if !c.IsOk() || c.Value().Key != "billing_desk" || len(c.Value().Permissions) != 2 {
		t.Fatalf("create custom operator role: %+v", c)
	}
	if again := k.svc.CreateRole(ctx, OperatorRoleInput{Name: "Billing desk", Actor: &sup}); again.IsOk() || code(again) != CodeRoleExists.Identity {
		t.Fatalf("duplicate name should conflict, got %v", code(again))
	}
	// edit a built-in, then reset it
	u := k.svc.UpdateRole(ctx, "support", OperatorRoleInput{Permissions: []string{"admin.businesses.list"}, Actor: &sup})
	if !u.IsOk() || len(u.Value().Permissions) != 1 {
		t.Fatalf("built-in operator role must be editable: %+v", u)
	}
	rst := k.svc.ResetRole(ctx, "support", &sup)
	if !rst.IsOk() || len(rst.Value().Permissions) < 5 {
		t.Fatalf("reset should restore the template, got %+v", rst)
	}
	// super admin is the recovery role: fixed
	if lock := k.svc.UpdateRole(ctx, "super_admin", OperatorRoleInput{Permissions: []string{}, Actor: &sup}); lock.IsOk() || code(lock) != CodeRoleLocked.Identity {
		t.Fatalf("super admin must stay fixed, got %v", code(lock))
	}
}

func TestOperatorRoles_CannotGrantBeyondWhatYouHold(t *testing.T) {
	k, _ := seeded(t)
	sup := superPrincipal(seedAdmin(k, auth.AdminRoleSupport))
	r := k.svc.CreateRole(context.Background(), OperatorRoleInput{Name: "Sneaky", Permissions: []string{"admin.money.refund"}, Actor: &sup})
	if r.IsOk() || code(r) != CodeCannotGrant.Identity {
		t.Fatalf("a support operator cannot put money refund in a role, got %v", code(r))
	}
}

func TestOperatorRoles_CustomRoleUsableForAnOperator(t *testing.T) {
	k, sup := seeded(t)
	ctx := context.Background()
	k.svc.CreateRole(ctx, OperatorRoleInput{Name: "Billing desk", Permissions: []string{"admin.money.overview"}, Actor: &sup})
	r := k.svc.CreateAdmin(ctx, sup, CreateAdminReq{Email: "bd@servd.test", Role: "billing_desk"})
	if !r.IsOk() {
		t.Fatalf("an operator can be given a custom role: %v", code(r))
	}
}

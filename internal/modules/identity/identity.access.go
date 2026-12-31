package identity

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"servd/backend/internal/cosmos/access"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/cosmos/templates"
	"servd/backend/internal/platform/httpx"
)

// authorizeAccessChange enforces, for one staff PATCH, what the actor may change (sprint 022 D22-28):
// each kind of change needs its own permission, and nothing may be given that the actor does not hold
// themselves. Returns a failure to stop with, or nil. An empty Actor (internal callers) skips the check.
func (s *service) authorizeAccessChange(ctx context.Context, businessID uuid.UUID, target UserRow, in StaffUpdateInput) *httpx.Failure {
	a := in.Actor
	if a == nil {
		return nil
	}
	need := func(p catalogue.Perm) *httpx.Failure {
		d := access.Authorize(a.Set, p, access.Entitlements{}, access.ActiveStanding())
		if !d.Allowed {
			f := httpx.NewFailure(d.Code)
			return &f
		}
		return nil
	}
	selfAccess := a.UserID == target.ID
	touchesAccess := in.RoleID != nil || in.RoleIDs != nil || in.Extras != nil || in.Removals != nil || in.Active != nil
	if selfAccess && touchesAccess {
		f := httpx.NewFailure(access.CodeEscalation) // nobody changes their own access
		return &f
	}
	if in.RoleID != nil || in.RoleIDs != nil {
		if f := need(catalogue.PermTeamStaffAssignRole); f != nil {
			return f
		}
		for _, rid := range s.requestedRoleIDs(in) {
			role, ok, err := s.repo.GetRole(ctx, businessID, rid)
			if err != nil || !ok {
				continue // existence is validated by the caller
			}
			if !access.CanGrant(a.Set, toPerms(role.Permissions)...) {
				f := httpx.NewFailure(access.CodeEscalation)
				return &f
			}
		}
	}
	if in.Extras != nil || in.Removals != nil {
		if f := need(catalogue.PermTeamStaffPermissionOverride); f != nil {
			return f
		}
		if in.Extras != nil && !access.CanGrant(a.Set, toPerms(*in.Extras)...) {
			f := httpx.NewFailure(access.CodeEscalation)
			return &f
		}
	}
	if in.Active != nil {
		p := catalogue.PermTeamAccessRevoke
		if *in.Active {
			p = catalogue.PermTeamAccessGrant
		}
		if f := need(p); f != nil {
			return f
		}
	}
	if in.Note != nil {
		if f := need(catalogue.PermTeamAccessSetNote); f != nil {
			return f
		}
	}
	if in.HomeBranchID != nil || in.BranchIDs != nil {
		if f := need(catalogue.PermTeamStaffSetBranches); f != nil {
			return f
		}
	}
	return nil
}

func toPerms(in []string) []catalogue.Perm {
	out := make([]catalogue.Perm, 0, len(in))
	for _, k := range in {
		out = append(out, catalogue.Perm(k))
	}
	return out
}

// requestedRoleIDs is the full list of role ids a PATCH asks for (roleId, then roleIds).
func (s *service) requestedRoleIDs(in StaffUpdateInput) []uuid.UUID {
	var out []uuid.UUID
	add := func(v string) {
		if id, err := uuid.Parse(strings.TrimSpace(v)); err == nil {
			out = append(out, id)
		}
	}
	if in.RoleID != nil {
		add(*in.RoleID)
	}
	if in.RoleIDs != nil {
		for _, v := range *in.RoleIDs {
			add(v)
		}
	}
	return out
}

// applyAccessChange writes the Cosmos parts of a staff PATCH: the role set, the extras/removals, the note.
// Roles must exist in this business and none may be the Owner role.
func (s *service) applyAccessChange(ctx context.Context, businessID, userID uuid.UUID, in StaffUpdateInput) *httpx.Failure {
	if in.RoleIDs != nil {
		var ids []uuid.UUID
		for _, v := range *in.RoleIDs {
			id, err := uuid.Parse(strings.TrimSpace(v))
			if err != nil {
				f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{"roleIds": "must be valid ids"})
				return &f
			}
			role, ok, rerr := s.repo.GetRole(ctx, businessID, id)
			if rerr != nil {
				f := httpx.NewFailure(CodePersist).WithDiagnostic("get role: " + rerr.Error())
				return &f
			}
			if !ok {
				f := httpx.NewFailure(CodeRoleNotFound)
				return &f
			}
			if role.Kind == "owner" {
				f := httpx.NewFailure(CodeCannotAssignOwner)
				return &f
			}
			ids = append(ids, id)
		}
		if err := s.repo.SetMembershipRoles(ctx, userID, ids); err != nil {
			f := httpx.NewFailure(CodePersist).WithDiagnostic("set roles: " + err.Error())
			return &f
		}
	} else if in.RoleID != nil {
		if id, err := uuid.Parse(strings.TrimSpace(*in.RoleID)); err == nil {
			if err := s.repo.SetMembershipRoles(ctx, userID, []uuid.UUID{id}); err != nil {
				f := httpx.NewFailure(CodePersist).WithDiagnostic("set roles: " + err.Error())
				return &f
			}
		}
	}
	if in.Extras != nil || in.Removals != nil {
		if f := s.replaceGrants(ctx, userID, in); f != nil {
			return f
		}
	}
	if in.Note != nil {
		n := strings.TrimSpace(*in.Note)
		var np *string
		if n != "" {
			np = &n
		}
		if err := s.repo.SetStatusNote(ctx, userID, np); err != nil {
			f := httpx.NewFailure(CodePersist).WithDiagnostic("set note: " + err.Error())
			return &f
		}
	}
	return nil
}

func (s *service) replaceGrants(ctx context.Context, userID uuid.UUID, in StaffUpdateInput) *httpx.Failure {
	cur, err := s.repo.MembershipGrants(ctx, userID)
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("list grants: " + err.Error())
		return &f
	}
	want := map[string]string{} // permission -> effect
	for _, g := range cur {
		want[g.Permission] = g.Effect
	}
	if in.Extras != nil || in.Removals != nil {
		if in.Extras != nil {
			for k, e := range want {
				if e == "grant" {
					delete(want, k)
				}
			}
			for _, k := range sanitizePerms(*in.Extras) {
				want[k] = "grant"
			}
		}
		if in.Removals != nil {
			for k, e := range want {
				if e == "revoke" {
					delete(want, k)
				}
			}
			for _, k := range sanitizePerms(*in.Removals) {
				want[k] = "revoke"
			}
		}
	}
	for _, g := range cur {
		if _, keep := want[g.Permission]; !keep {
			if err := s.repo.DeleteMembershipGrant(ctx, userID, g.Permission); err != nil {
				f := httpx.NewFailure(CodePersist).WithDiagnostic("delete grant: " + err.Error())
				return &f
			}
		}
	}
	for k, e := range want {
		if err := s.repo.UpsertMembershipGrant(ctx, userID, k, e, nil, nil); err != nil {
			f := httpx.NewFailure(CodePersist).WithDiagnostic("upsert grant: " + err.Error())
			return &f
		}
	}
	return nil
}

// decorateAccess fills the Cosmos fields on a UserView (roles held, extras, removals, note).
func (s *service) decorateAccess(ctx context.Context, v *UserView, u UserRow) {
	v.RoleIDs, v.Extras, v.Removals = []string{}, []string{}, []string{}
	if ids, err := s.repo.MembershipRoleIDs(ctx, u.ID); err == nil {
		for _, id := range ids {
			v.RoleIDs = append(v.RoleIDs, id.String())
		}
	}
	if len(v.RoleIDs) == 0 && v.RoleID != nil {
		v.RoleIDs = []string{*v.RoleID}
	}
	if gs, err := s.repo.MembershipGrants(ctx, u.ID); err == nil {
		for _, g := range gs {
			if g.Effect == "revoke" {
				v.Removals = append(v.Removals, g.Permission)
			} else {
				v.Extras = append(v.Extras, g.Permission)
			}
		}
	}
	v.StatusNote = u.StatusNote
}

// ResetRole puts a built-in role back to its template's current permissions (D22-14). Custom roles have
// no template and are refused; the Owner role is fixed.
func (s *service) ResetRole(ctx context.Context, businessID, roleID uuid.UUID, actor *Actor) httpx.ServiceResult[RoleView] {
	role, found, err := s.repo.GetRole(ctx, businessID, roleID)
	if err != nil {
		return httpx.Err[RoleView](httpx.NewFailure(CodePersist).WithDiagnostic("get role: " + err.Error()))
	}
	if !found {
		return fail[RoleView](CodeUserNotFound)
	}
	key := ""
	if role.TemplateKey != nil {
		key = *role.TemplateKey
	}
	if role.Kind != "builtin" || key == "" || key == "owner" {
		return fail[RoleView](CodeRoleLimit)
	}
	t, ok := templates.Business(key)
	if !ok {
		return fail[RoleView](CodeRoleLimit)
	}
	perms := sanitizePerms(templates.Strings(t.Permissions))
	if actor != nil && !access.CanGrant(actor.Set, toPerms(perms)...) {
		return httpx.Err[RoleView](httpx.NewFailure(access.CodeEscalation))
	}
	row, err := s.repo.UpdateRole(ctx, businessID, roleID, "", perms, role.BranchOnly, role.Description, role.Apps)
	if err != nil {
		return httpx.Err[RoleView](httpx.NewFailure(CodePersist).WithDiagnostic("reset role: " + err.Error()))
	}
	_ = s.repo.SetRoleTemplate(ctx, businessID, roleID, key, templates.Version())
	return httpx.Ok(toRoleView(row), CodeRoleSaved)
}

// withLegacyNames appends the old 15 permission names a person effectively holds (any of the keys each one
// expanded into), so web apps that have not moved to the new keys yet keep working during the roll-out.
// Remove once every app reads catalogue keys (sprint 022 stage 6).
func withLegacyNames(perms []string) []string {
	have := map[string]bool{}
	for _, p := range perms {
		have[p] = true
	}
	out := append([]string{}, perms...)
	for _, name := range []string{"take-orders", "table-calls", "mark-served", "edit-orders", "cancel-orders", "collect-payments", "print-bills", "issue-refunds", "sold-out", "edit-menus", "manage-tables", "view-reports", "manage-staff", "manage-branches", "request-payouts"} {
		ks, _ := templates.Legacy(name)
		for _, k := range ks {
			if have[string(k)] {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// checkSeatsOnUpdate works out what the person would hold after this PATCH and refuses a new seat the plan
// cannot hold. Only role/extras/removals changes can add a seat.
func (s *service) checkSeatsOnUpdate(ctx context.Context, businessID uuid.UUID, target UserRow, in StaffUpdateInput) *httpx.Failure {
	if in.RoleID == nil && in.RoleIDs == nil && in.Extras == nil && in.Removals == nil {
		return nil
	}
	roleIDs := s.requestedRoleIDs(in)
	if in.RoleIDs == nil && in.RoleID == nil {
		roleIDs, _ = s.repo.MembershipRoleIDs(ctx, target.ID)
	}
	var extras, removals []string
	if cur, err := s.repo.MembershipGrants(ctx, target.ID); err == nil {
		for _, g := range cur {
			if g.Effect == "revoke" {
				removals = append(removals, g.Permission)
			} else {
				extras = append(extras, g.Permission)
			}
		}
	}
	if in.Extras != nil {
		extras = sanitizePerms(*in.Extras)
	}
	if in.Removals != nil {
		removals = sanitizePerms(*in.Removals)
	}
	want, wantOwner, err := s.prospectiveSet(ctx, businessID, roleIDs, extras, removals)
	if err != nil {
		return nil
	}
	return s.checkSeats(ctx, businessID, target.ID, want, wantOwner)
}

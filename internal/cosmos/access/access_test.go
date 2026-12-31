package access

import (
	"servd/backend/internal/cosmos/catalogue"
	"testing"

	c "servd/backend/internal/cosmos/catalogue"
)

func role(ps ...c.Perm) []c.Perm { return ps }

func TestResolve_UnionOfRolesIsHeldByReference(t *testing.T) {
	waiter := role(c.PermOrderBoardView, c.PermCallAccept)
	kitchen := role(c.PermTicketStart)
	held := Resolve(Assignment{Roles: [][]c.Perm{waiter, kitchen}}, ResolveOpts{})
	for _, p := range []c.Perm{c.PermOrderBoardView, c.PermCallAccept, c.PermTicketStart} {
		if !held.Has(p) {
			t.Errorf("union should hold %s", p)
		}
	}
	// someone else's permission is not leaked in
	if held.Has(c.PermPaymentRefund) {
		t.Errorf("must not hold payment.refund")
	}
}

func TestResolve_ExtrasAdd_RemovalsWin(t *testing.T) {
	a := Assignment{
		Roles:    [][]c.Perm{role(c.PermOrderBoardView, c.PermCallAccept)},
		Extras:   []c.Perm{c.PermReportSummaryView, c.PermCallAccept}, // extra duplicates a role grant
		Removals: []c.Perm{c.PermCallAccept},                          // ...and the removal beats both
	}
	held := Resolve(a, ResolveOpts{})
	if !held.Has(c.PermReportSummaryView) {
		t.Errorf("extra should be held")
	}
	if held.Has(c.PermCallAccept) {
		t.Errorf("a removal always wins over a role and an extra (the 'manager opens the waiter app but takes no calls' case)")
	}
}

func TestResolve_BaselineForEveryMembership_RevocableExceptSignIn(t *testing.T) {
	held := Resolve(Assignment{}, ResolveOpts{})
	if !held.Has(c.PermOrgSettingsView) || !held.Has(c.PermAuthLogin) {
		t.Fatalf("baseline should include org.settings.view and auth.login")
	}
	held = Resolve(Assignment{Removals: []c.Perm{c.PermOrgSettingsView, c.PermAuthLogin}}, ResolveOpts{})
	if held.Has(c.PermOrgSettingsView) {
		t.Errorf("a revocable baseline permission can be removed per person (D22-36)")
	}
	if !held.Has(c.PermAuthLogin) {
		t.Errorf("auth.login is a sign-in rule: removal is ignored, disable access instead (D22-36)")
	}
}

func TestResolve_OwnerFloorCannotBeRemoved(t *testing.T) {
	a := Assignment{Roles: [][]c.Perm{role(c.PermOrgAccountDelete, c.PermTeamRolesCreate)}, Removals: []c.Perm{c.PermOrgAccountDelete, c.PermTeamRolesCreate}}
	owner := Resolve(a, ResolveOpts{Owner: true})
	if !owner.Has(c.PermOrgAccountDelete) || !owner.Has(c.PermTeamRolesCreate) {
		t.Errorf("owner keeps delete-restaurant and manage-roles whatever is removed (D22-8)")
	}
	notOwner := Resolve(a, ResolveOpts{})
	if notOwner.Has(c.PermOrgAccountDelete) {
		t.Errorf("a non-owner with the removal must not hold it")
	}
}

func TestCanGrant_OnlyWhatYouHold(t *testing.T) {
	manager := NewSet(c.PermOrderBoardView, c.PermTeamStaffInvite, c.PermTeamStaffAssignRole)
	if !CanGrant(manager, c.PermOrderBoardView) {
		t.Errorf("manager may hand out what they hold")
	}
	if CanGrant(manager, c.PermOrderBoardView, c.PermFinancePayoutsApprove) {
		t.Errorf("manager must not hand out finance.payouts.approve they don't hold (D22-28)")
	}
	if got := Ungrantable(manager, c.PermOrderBoardView, c.PermFinancePayoutsApprove); len(got) != 1 || got[0] != c.PermFinancePayoutsApprove {
		t.Errorf("ungrantable = %v", got)
	}
}

func TestAuthorize_AllowedAndMissing(t *testing.T) {
	held := NewSet(c.PermOrderBoardView)
	ok := Authorize(held, c.PermOrderBoardView, Entitlements{}, ActiveStanding())
	if !ok.Allowed {
		t.Fatalf("held permission should be allowed: %+v", ok)
	}
	no := Authorize(held, c.PermOrderCancel, Entitlements{}, ActiveStanding())
	if no.Allowed || no.Reason != ReasonMissing || no.Effect != c.EffectLock {
		t.Fatalf("missing action should be refused with lock: %+v", no)
	}
	if no.Code.Identity != "SV-PERM-ERR-"+pad4(c.MustGet(c.PermOrderCancel).CodeNo) {
		t.Fatalf("code should be the permission's own, got %s", no.Code.Identity)
	}
	view := Authorize(held, c.PermReportSummaryView, Entitlements{}, ActiveStanding())
	if view.Effect != c.EffectHide {
		t.Fatalf("a missing view should hide (D22-27), got %s", view.Effect)
	}
}

func TestAuthorize_StandingOverridesEverything(t *testing.T) {
	held := NewSet(c.PermOrderBoardView)
	st := ActiveStanding()
	st.MembershipActive, st.MembershipNote = false, "Under review this week"
	d := Authorize(held, c.PermOrderBoardView, Entitlements{}, st)
	if d.Allowed || d.Reason != ReasonDisabled || d.Effect != c.EffectGate || d.Note != "Under review this week" {
		t.Fatalf("disabled person: want gate + owner note, got %+v", d)
	}
	// but they can still sign out
	if out := Authorize(held, c.PermAuthLogout, Entitlements{}, st); !out.Allowed && out.Reason == ReasonDisabled {
		t.Fatalf("sign-out must stay reachable while disabled: %+v", out)
	}
	st = ActiveStanding()
	st.BusinessActive = false
	if d := Authorize(held, c.PermOrderBoardView, Entitlements{}, st); d.Reason != ReasonSuspended {
		t.Fatalf("suspended restaurant: %+v", d)
	}
	st = ActiveStanding()
	st.Maintenance = true
	if d := Authorize(held, c.PermOrderBoardView, Entitlements{}, st); d.Reason != ReasonMaintenance {
		t.Fatalf("maintenance: %+v", d)
	}
}

func TestAuthorize_PlanFeatureGivesUpsell(t *testing.T) {
	held := NewSet(c.PermReportExportCsv)
	d := Authorize(held, c.PermReportExportCsv, Entitlements{Features: map[string]bool{"csv_export": false}}, ActiveStanding())
	if d.Allowed || d.Reason != ReasonNotEntitled || d.Effect != c.EffectUpsell || d.Code.Identity != CodeNotEntitled.Identity {
		t.Fatalf("export without the plan feature: want upsell, got %+v", d)
	}
	d = Authorize(held, c.PermReportExportCsv, Entitlements{Features: map[string]bool{"csv_export": true}}, ActiveStanding())
	if !d.Allowed {
		t.Fatalf("export with the plan feature and the permission: %+v", d)
	}
	// the plan alone is not enough: the person must also hold the permission
	d = Authorize(NewSet(), c.PermReportExportCsv, Entitlements{Features: map[string]bool{"csv_export": true}}, ActiveStanding())
	if d.Allowed || d.Reason != ReasonMissing {
		t.Fatalf("entitled plan but no permission: %+v", d)
	}
}

func TestSeats_CountPeopleWhoCanOpenTheApp_BlockNewKeepExisting(t *testing.T) {
	a := NewSet(c.PermAppWaiterOpen)
	b := NewSet(c.PermAppWaiterOpen, c.PermAppKitchenOpen) // can open both: one seat in each
	cc := NewSet(c.PermAppKitchenOpen)
	team := []Set{a, b, cc}
	if got := Seats(team, c.PermAppWaiterOpen); got != 2 {
		t.Fatalf("waiter seats = %d, want 2", got)
	}
	if got := Seats(team, c.PermAppKitchenOpen); got != 2 {
		t.Fatalf("kitchen seats = %d, want 2", got)
	}
	// Starter: 2 waiters. A third is refused; existing holders are untouched (D22-10).
	if d := CheckSeat(c.PermAppWaiterOpen, 2, 2); d.Allowed || d.Reason != ReasonSeatLimit || d.Effect != c.EffectMeter {
		t.Fatalf("third waiter on Starter: want meter refusal, got %+v", d)
	}
	if d := CheckSeat(c.PermAppWaiterOpen, 6, -1); !d.Allowed {
		t.Fatalf("unlimited plan: %+v", d)
	}
	if !a.Has(c.PermAppWaiterOpen) {
		t.Fatalf("existing holder must keep the permission after a downgrade")
	}
}

func TestSet_BitsetRoundTripAndTokenSize(t *testing.T) {
	all := Set{}
	for _, p := range c.All() {
		all.Add(p.Key)
	}
	enc := all.Encode()
	if len(enc) > 80 {
		t.Fatalf("the whole catalogue must fit in ~80 base64 chars, got %d", len(enc))
	}
	back, err := Decode(enc)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if back.Len() != len(c.All()) {
		t.Fatalf("round trip lost permissions: %d != %d", back.Len(), len(c.All()))
	}
	small := NewSet(c.PermOrderBoardView, c.PermCallAccept)
	sb, _ := Decode(small.Encode())
	if !sb.Has(c.PermOrderBoardView) || !sb.Has(c.PermCallAccept) || sb.Has(c.PermPaymentRefund) {
		t.Fatalf("sparse round trip wrong: %v", sb.Perms())
	}
	if _, err := Decode("!!!"); err == nil {
		t.Fatalf("bad input must error")
	}
}

func pad4(n int) string {
	s := "0000"
	for n > 0 {
		s = s + string(rune('0'+n%10))
		n /= 10
	}
	// reverse the appended digits
	digits := s[4:]
	r := []byte(digits)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	out := "0000" + string(r)
	return out[len(out)-4:]
}

func TestResolve_QueryPermissionsComeWithAScreenPermissionInTheirDomain(t *testing.T) {
	// table.slug.check and tax.preview are query permissions (not grantable). Holding any table / tax
	// permission implies them; holding something in an unrelated domain does not.
	tableHolder := Resolve(Assignment{Roles: [][]catalogue.Perm{{catalogue.PermTableCreate}}}, ResolveOpts{})
	if !tableHolder.Has(catalogue.PermTableSlugCheck) {
		t.Fatal("a table.create holder should get table.slug.check")
	}
	if tableHolder.Has(catalogue.PermTaxPreview) {
		t.Fatal("table.create must not imply tax.preview")
	}
	none := Resolve(Assignment{}, ResolveOpts{})
	if none.Has(catalogue.PermTableSlugCheck) {
		t.Fatal("nobody gets query permissions for free")
	}
	removed := Resolve(Assignment{Roles: [][]catalogue.Perm{{catalogue.PermTableCreate}}, Removals: []catalogue.Perm{catalogue.PermTableSlugCheck}}, ResolveOpts{})
	_ = removed // removal of a non-grantable query perm is allowed by the engine; asserted by the live matrix
}

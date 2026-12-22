package menu

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// addMenu adds a live menu (with one category + one dish) to the fake repo and returns its id.
func addMenu(f *fakeRepo, biz uuid.UUID, name string, z int32, live bool, schedule string) uuid.UUID {
	gid, cid := uuid.New(), uuid.New()
	f.groups = append(f.groups, MenuGroupRow{ID: gid, BusinessID: biz, Name: name, Live: live, ZOrder: z, Schedule: schedule})
	f.cats[gid] = []CategoryRow{{ID: cid, MenuGroupID: gid, Name: name + " cat", Visible: true}}
	f.items[gid] = []ItemRow{{ID: uuid.New(), MenuGroupID: gid, CategoryID: cid, BusinessID: biz, Name: name + " dish", Status: "available", BasePriceMinor: i64(100000)}}
	return gid
}

func menuNames(v GuestMenuView) []string {
	out := []string{}
	for _, m := range v.Menus {
		out = append(out, m.MenuGroup.Name)
	}
	return out
}

// Monday 2026-12-21 12:30 in Lagos (UTC+1).
var mondayNoon = time.Date(2026, 12, 21, 11, 30, 0, 0, time.UTC)

func guestSvc(f *fakeRepo, scope GuestScope, now time.Time) *service {
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN")
	svc.now = func() time.Time { return now }
	return svc
}

func TestGuestSeesEveryLiveAssignedMenu_NotJustTheFirst(t *testing.T) {
	f, scope, firstID := buildMenu() // "All day", live, no schedule
	biz := scope.BusinessID
	dinner := addMenu(f, biz, "Dinner", 2, true, "[]")
	addMenu(f, biz, "Unassigned", 3, true, "[]")
	f.tableGroups[scope.TableID] = []uuid.UUID{firstID, dinner}

	v := guestSvc(f, scope, mondayNoon).GuestMenuByToken(context.Background(), "QR").Value()
	if got := menuNames(v); len(got) != 2 || got[0] != "All day" || got[1] != "Dinner" {
		t.Fatalf("menus = %v, want [All day Dinner] (assigned only, display order)", got)
	}
	// legacy single-menu fields mirror the first menu
	if v.MenuGroup.Name != "All day" || len(v.Categories) != len(v.Menus[0].Categories) {
		t.Fatalf("legacy fields must mirror Menus[0]: %+v", v.MenuGroup)
	}
}

func TestTableWithNoAssignmentSeesAllBranchMenus(t *testing.T) {
	f, scope, _ := buildMenu()
	addMenu(f, scope.BusinessID, "Drinks", 2, true, "[]")
	addMenu(f, scope.BusinessID, "Draft", 3, false, "[]") // drafts never show
	v := guestSvc(f, scope, mondayNoon).GuestMenuByToken(context.Background(), "QR").Value()
	if got := menuNames(v); len(got) != 2 || got[1] != "Drinks" {
		t.Fatalf("menus = %v, want [All day Drinks]", got)
	}
}

func TestScheduleIsAppliedToWhatGuestsSee(t *testing.T) {
	f, scope, _ := buildMenu()
	biz := scope.BusinessID
	addMenu(f, biz, "Lunch", 2, true, `[{"days":[1,2,3,4,5],"start":"11:00","end":"16:00"}]`)  // Mon–Fri 11–16
	addMenu(f, biz, "Dinner", 3, true, `[{"days":[1,2,3,4,5],"start":"17:00","end":"23:00"}]`) // Mon–Fri 17–23
	addMenu(f, biz, "Brunch", 4, true, `[{"days":[0,6],"start":"09:00","end":"14:00"}]`)       // weekends

	cases := map[string]struct {
		when time.Time
		want []string
	}{
		"Mon 12:30 — lunch window":  {mondayNoon, []string{"All day", "Lunch"}},
		"Mon 18:30 — dinner window": {time.Date(2026, 12, 21, 17, 30, 0, 0, time.UTC), []string{"All day", "Dinner"}},
		"Sat 10:00 — brunch":        {time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC), []string{"All day", "Brunch"}},
		"Mon 03:00 — only all-day":  {time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC), []string{"All day"}},
	}
	for name, c := range cases {
		v := guestSvc(f, scope, c.when).GuestMenuByToken(context.Background(), "QR").Value()
		got := menuNames(v)
		if len(got) != len(c.want) {
			t.Errorf("%s: menus = %v, want %v", name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: menus = %v, want %v", name, got, c.want)
			}
		}
	}
}

func TestClosedVsNothingPublished(t *testing.T) {
	// live menus exist but every one is outside its schedule → "closed right now", not "no menu"
	f, scope, _ := buildMenu()
	f.groups = nil
	addMenu(f, scope.BusinessID, "Lunch", 1, true, `[{"days":[1],"start":"11:00","end":"16:00"}]`)
	res := guestSvc(f, scope, time.Date(2026, 12, 21, 20, 0, 0, 0, time.UTC)).GuestMenuByToken(context.Background(), "QR")
	assertFailCode(t, res.IsOk(), res.Failure().Code.Identity, CodeMenuClosed.Identity)

	// only a draft exists → nothing published
	f2, scope2, _ := buildMenu()
	f2.groups = nil
	addMenu(f2, scope2.BusinessID, "Draft", 1, false, "[]")
	res2 := guestSvc(f2, scope2, mondayNoon).GuestMenuByToken(context.Background(), "QR")
	assertFailCode(t, res2.IsOk(), res2.Failure().Code.Identity, CodeNoLiveMenu.Identity)

	// table assigned to a menu that is out of schedule, while another branch menu is open → still closed
	f3, scope3, _ := buildMenu()
	f3.groups = nil
	closed := addMenu(f3, scope3.BusinessID, "Lunch", 1, true, `[{"days":[1],"start":"11:00","end":"16:00"}]`)
	addMenu(f3, scope3.BusinessID, "Always", 2, true, "[]")
	f3.tableGroups[scope3.TableID] = []uuid.UUID{closed}
	res3 := guestSvc(f3, scope3, time.Date(2026, 12, 21, 20, 0, 0, 0, time.UTC)).GuestMenuByToken(context.Background(), "QR")
	assertFailCode(t, res3.IsOk(), res3.Failure().Code.Identity, CodeMenuClosed.Identity)
}

func assertFailCode(t *testing.T, ok bool, got, want string) {
	t.Helper()
	if ok || got != want {
		t.Fatalf("want failure %s, got ok=%v code=%s", want, ok, got)
	}
}

func TestEmptyMenuGetsNoTab(t *testing.T) {
	f, scope, _ := buildMenu()
	gid := addMenu(f, scope.BusinessID, "Empty", 2, true, "[]")
	f.items[gid] = nil // live menu with no dishes
	v := guestSvc(f, scope, mondayNoon).GuestMenuByToken(context.Background(), "QR").Value()
	if got := menuNames(v); len(got) != 1 || got[0] != "All day" {
		t.Fatalf("menus = %v, want [All day] (empty menus are skipped)", got)
	}
}

// Every code this module registers must have message text, or the server refuses to boot (messages.MustHave
// in Module.Init). Unit tests that build the service directly never run that check — this one does.
func TestModuleBootsWithAllMessages(t *testing.T) {
	if err := (&Module{}).Init(context.Background()); err != nil {
		t.Fatalf("menu module startup check failed: %v", err)
	}
}

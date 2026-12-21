package menu

import (
	"context"
	"testing"
	"time"

	"servd/backend/internal/platform/auth"

	"github.com/google/uuid"
)

// previewSvc builds a service whose clock is fixed to a Monday 12:30 (WAT, the default zone) and whose
// repo has three menus: live-all-day, live-but-weekends-only (off schedule now), and a draft.
func previewSvc(t *testing.T) (*service, uuid.UUID, []uuid.UUID) {
	t.Helper()
	f, scope, liveID := buildMenu()
	biz := scope.BusinessID
	weekendID, draftID := uuid.New(), uuid.New()
	f.groups = []MenuGroupRow{
		{ID: liveID, BusinessID: biz, Name: "All day", Live: true, Schedule: `[]`},
		{ID: weekendID, BusinessID: biz, Name: "Brunch", Live: true, Schedule: `[{"days":[0,6],"start":"09:00","end":"14:00"}]`},
		{ID: draftID, BusinessID: biz, Name: "AI-Snap import", Live: false, Schedule: `[]`},
	}
	svc := NewService(f, fakeTokens{scope: scope, ok: true}, fakeBiz{}, "NGN")
	svc.previewSecret = "test-secret"
	// 2026-12-21 is a Monday; 11:30 UTC = 12:30 in Lagos.
	svc.now = func() time.Time { return time.Date(2026, 12, 21, 11, 30, 0, 0, time.UTC) }
	return svc, biz, []uuid.UUID{liveID, weekendID, draftID}
}

func TestPreviewAllMenusIsScheduleAware(t *testing.T) {
	svc, biz, _ := previewSvc(t)
	link := svc.PreviewLink(context.Background(), biz, PreviewLinkReq{})
	if !link.IsOk() {
		t.Fatalf("mint: %s", link.Failure().Code.Identity)
	}
	res := svc.GuestPreview(context.Background(), link.Value().Token)
	if !res.IsOk() {
		t.Fatalf("preview: %s", res.Failure().Code.Identity)
	}
	v := res.Value()
	if !v.Preview || v.Single || len(v.Menus) != 3 {
		t.Fatalf("preview=%v single=%v menus=%d", v.Preview, v.Single, len(v.Menus))
	}
	got := map[string]string{}
	for _, m := range v.Menus {
		got[m.MenuGroup.Name] = m.Status
	}
	want := map[string]string{"All day": PreviewLive, "Brunch": PreviewOffSchedule, "AI-Snap import": PreviewDraft}
	for name, st := range want {
		if got[name] != st {
			t.Errorf("%s status = %q, want %q", name, got[name], st)
		}
	}
	// a menu's content renders through the same guest builder (the live one has the seeded Mains)
	if len(v.Menus[0].Categories) == 0 {
		t.Error("live menu should carry its categories")
	}
}

func TestPreviewSingleMenuAndTenantScope(t *testing.T) {
	svc, biz, ids := previewSvc(t)
	one := svc.PreviewLink(context.Background(), biz, PreviewLinkReq{GroupID: ids[2].String()}) // the draft
	if !one.IsOk() || one.Value().GroupID != ids[2].String() {
		t.Fatal("single-menu mint failed")
	}
	res := svc.GuestPreview(context.Background(), one.Value().Token)
	if !res.IsOk() || !res.Value().Single || len(res.Value().Menus) != 1 || res.Value().Menus[0].Status != PreviewDraft {
		t.Fatalf("single preview wrong: %+v", res.Value())
	}
	// a menu that isn't this business's can't be linked (tenant-scoped ⇒ not found)
	foreign := svc.PreviewLink(context.Background(), uuid.New(), PreviewLinkReq{GroupID: ids[0].String()})
	if foreign.IsOk() {
		t.Fatal("must not mint a link to another business's menu")
	}
	if bad := svc.PreviewLink(context.Background(), biz, PreviewLinkReq{GroupID: "nope"}); bad.IsOk() {
		t.Fatal("malformed groupId must be rejected")
	}
}

func TestPreviewTokenRejection(t *testing.T) {
	svc, biz, _ := previewSvc(t)
	tok := svc.PreviewLink(context.Background(), biz, PreviewLinkReq{}).Value().Token
	for name, bad := range map[string]string{
		"garbage":   "not-a-token",
		"empty":     "",
		"tampered":  tok[:len(tok)-2] + "xx",
		"other key": auth.SignPreview("another-secret", auth.PreviewClaims{BusinessID: biz}, time.Now().Add(time.Hour)),
	} {
		if r := svc.GuestPreview(context.Background(), bad); r.IsOk() || r.Failure().Code.Identity != CodeBadToken.Identity {
			t.Errorf("%s: want CodeBadToken", name)
		}
	}
	// expired: advance the clock past the TTL
	svc.now = func() time.Time { return time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC) }
	if r := svc.GuestPreview(context.Background(), tok); r.IsOk() {
		t.Error("an expired preview token must be rejected")
	}
	// previews disabled when no secret is configured
	svc.previewSecret = ""
	if r := svc.PreviewLink(context.Background(), biz, PreviewLinkReq{}); r.IsOk() {
		t.Error("no secret ⇒ no links")
	}
}

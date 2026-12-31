package menu

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// bulkFixture is a fake repo holding one menu with two dishes in one category, plus a second category.
func bulkFixture() (*fakeRepo, *service, uuid.UUID, uuid.UUID, []uuid.UUID, uuid.UUID) {
	biz, gid, cat, cat2 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	a, b := uuid.New(), uuid.New()
	f := &fakeRepo{
		groups: []MenuGroupRow{{ID: gid, BusinessID: biz, Name: "Lunch", Live: false, Schedule: "[]"}},
		itemByID: map[uuid.UUID]ItemRow{
			a: {ID: a, MenuGroupID: gid, CategoryID: cat, BusinessID: biz, Name: "Asun", Status: "available", BasePriceMinor: i64(500000)},
			b: {ID: b, MenuGroupID: gid, CategoryID: cat, BusinessID: biz, Name: "Beef", Status: "sold_out", BasePriceMinor: i64(500000)},
		},
	}
	svc := NewService(f, fakeTokens{}, fakeBiz{}, "NGN")
	return f, svc, biz, gid, []uuid.UUID{a, b}, cat2
}

func ids(us ...uuid.UUID) []string {
	out := make([]string, 0, len(us))
	for _, u := range us {
		out = append(out, u.String())
	}
	return out
}

func TestItemsBulk_StatusMoveDuplicateDelete(t *testing.T) {
	_, svc, biz, _, items, cat2 := bulkFixture()
	ctx := context.Background()

	for _, tc := range []ItemBulkReq{
		{Action: ItemBulkStatus, IDs: ids(items...), Payload: ItemBulkPayload{Status: "sold_out"}},
		{Action: ItemBulkStatus, IDs: ids(items...), Payload: ItemBulkPayload{Status: "hidden"}},
		{Action: ItemBulkMoveCategory, IDs: ids(items...), Payload: ItemBulkPayload{CategoryID: cat2.String()}},
		{Action: ItemBulkDuplicate, IDs: ids(items...)},
		{Action: ItemBulkDelete, IDs: ids(items...)},
	} {
		r := svc.ItemsBulk(ctx, biz, "u1", tc)
		if !r.IsOk() {
			t.Fatalf("%s: unexpected failure %v", tc.Action, r.Failure().Code.Identity)
		}
		got := r.Value()
		if got.Total != 2 || got.Succeeded != 2 || got.Failed != 0 || len(got.Results) != 2 {
			t.Fatalf("%s: want 2/2 ok, got %+v", tc.Action, got)
		}
		if r.SuccessCode().Identity != CodeBulkDone.Identity {
			t.Fatalf("%s: want %s, got %s", tc.Action, CodeBulkDone.Identity, r.SuccessCode().Identity)
		}
	}
}

func TestItemsBulk_PartialFailureListsTheMissingDish(t *testing.T) {
	_, svc, biz, _, items, _ := bulkFixture()
	ghost := uuid.New()
	r := svc.ItemsBulk(context.Background(), biz, "u1", ItemBulkReq{Action: ItemBulkStatus, IDs: ids(items[0], ghost), Payload: ItemBulkPayload{Status: "hidden"}})
	if !r.IsOk() {
		t.Fatalf("a partial batch is still a 200; got %v", r.Failure().Code.Identity)
	}
	got := r.Value()
	if got.Succeeded != 1 || got.Failed != 1 {
		t.Fatalf("want 1 ok + 1 failed, got %+v", got)
	}
	for _, it := range got.Results {
		if it.ID == ghost.String() && (it.OK || it.Code != CodeItemNotFound.Identity || it.Message == "") {
			t.Fatalf("ghost dish should fail with %s + a message, got %+v", CodeItemNotFound.Identity, it)
		}
	}
}

func TestItemsBulk_Guards(t *testing.T) {
	_, svc, biz, _, items, _ := bulkFixture()
	ctx := context.Background()
	cases := []struct {
		name string
		req  ItemBulkReq
		want string
	}{
		{"unknown action", ItemBulkReq{Action: "explode", IDs: ids(items...)}, CodeBulkBadAction.Identity},
		{"bad status", ItemBulkReq{Action: ItemBulkStatus, IDs: ids(items...), Payload: ItemBulkPayload{Status: "gone"}}, CodeValidation.Identity},
		{"no category", ItemBulkReq{Action: ItemBulkMoveCategory, IDs: ids(items...)}, CodeValidation.Identity},
		{"nothing selected", ItemBulkReq{Action: ItemBulkDelete}, CodeBulkNothing.Identity},
		{"invalid id", ItemBulkReq{Action: ItemBulkDelete, IDs: []string{"nope"}}, CodeValidation.Identity},
	}
	for _, tc := range cases {
		r := svc.ItemsBulk(ctx, biz, "u1", tc.req)
		if r.IsOk() || r.Failure().Code.Identity != tc.want {
			t.Fatalf("%s: want %s", tc.name, tc.want)
		}
	}
	many := make([]string, BulkMax+1)
	for i := range many {
		many[i] = uuid.NewString()
	}
	if r := svc.ItemsBulk(ctx, biz, "u1", ItemBulkReq{Action: ItemBulkDelete, IDs: many}); r.IsOk() || r.Failure().Code.Identity != CodeBulkTooMany.Identity {
		t.Fatal("over the cap must be refused")
	}
}

func TestGroupsBulk_PublishUnpublishDelete_AndTenantScope(t *testing.T) {
	_, svc, biz, gid, _, _ := bulkFixture()
	ctx := context.Background()
	for _, action := range []string{GroupBulkPublish, GroupBulkUnpublish, GroupBulkDelete} {
		r := svc.GroupsBulk(ctx, biz, "u1", GroupBulkReq{Action: action, IDs: ids(gid)})
		if !r.IsOk() || r.Value().Succeeded != 1 {
			t.Fatalf("%s: want 1 ok", action)
		}
	}
	// another restaurant's id for the same menu: refused per row (not found), never applied
	r := svc.GroupsBulk(ctx, uuid.New(), "u1", GroupBulkReq{Action: GroupBulkDelete, IDs: ids(gid)})
	if !r.IsOk() || r.Value().Failed != 1 || r.Value().Results[0].Code != CodeGroupNotFound.Identity {
		t.Fatalf("cross-tenant menu must fail per row with %s", CodeGroupNotFound.Identity)
	}
	if r := svc.GroupsBulk(ctx, biz, "u1", GroupBulkReq{Action: "rename", IDs: ids(gid)}); r.IsOk() || r.Failure().Code.Identity != CodeBulkBadAction.Identity {
		t.Fatal("unknown menu action must be refused")
	}
}

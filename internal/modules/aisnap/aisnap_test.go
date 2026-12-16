package aisnap

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

var testLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// ============================ fakes ============================

type fakeRepo struct {
	jobs map[string]jobDoc
}

func newFakeRepo() *fakeRepo { return &fakeRepo{jobs: map[string]jobDoc{}} }

func (f *fakeRepo) Insert(ctx context.Context, d jobDoc) error { f.jobs[d.ID] = d; return nil }
func (f *fakeRepo) Get(ctx context.Context, businessID, id string) (jobDoc, bool, error) {
	d, ok := f.jobs[id]
	if !ok || d.BusinessID != businessID {
		return jobDoc{}, false, nil
	}
	return d, true, nil
}
func (f *fakeRepo) List(ctx context.Context, businessID string, limit int64) ([]jobDoc, error) {
	var out []jobDoc
	for _, d := range f.jobs {
		if d.BusinessID == businessID {
			out = append(out, d)
		}
	}
	return out, nil
}
func (f *fakeRepo) Update(ctx context.Context, d jobDoc) error { f.jobs[d.ID] = d; return nil }
func (f *fakeRepo) EnsureIndexes(ctx context.Context) error    { return nil }

// fakeVision hands back a scriptable MockVision.
type fakeVision struct{ fail bool }

func (v fakeVision) Vision(ctx context.Context) (providers.MenuVision, error) {
	if v.fail {
		return failVision{}, nil
	}
	return providers.NewMockVision(testLog), nil
}

type failVision struct{}

func (failVision) Name() string { return "fail" }
func (failVision) Extract(ctx context.Context, imageURL string) (providers.VisionResult, error) {
	return providers.VisionResult{}, errContext
}

var errContext = &visionErr{}

type visionErr struct{}

func (*visionErr) Error() string { return "vision down" }

// fakeGate toggles the ai_snap entitlement.
type fakeGate struct{ on bool }

func (g fakeGate) FeatureEnabled(ctx context.Context, businessID uuid.UUID, feature string) (bool, error) {
	return g.on, nil
}

// fakePublisher records what it was asked to publish and hands back fake ids.
type fakePublisher struct {
	groups     int
	categories int
	items      []string
}

func (p *fakePublisher) EnsureGroup(ctx context.Context, businessID uuid.UUID, branchID, groupID *uuid.UUID) (uuid.UUID, error) {
	p.groups++
	if groupID != nil {
		return *groupID, nil
	}
	return uuid.New(), nil
}
func (p *fakePublisher) CreateCategory(ctx context.Context, businessID, groupID uuid.UUID, name string) (uuid.UUID, error) {
	p.categories++
	return uuid.New(), nil
}
func (p *fakePublisher) CreateItem(ctx context.Context, businessID, groupID, categoryID uuid.UUID, name string, priceMinor int64) (PublishedItem, error) {
	id := uuid.NewString()
	p.items = append(p.items, name)
	return PublishedItem{ID: id, Name: name}, nil
}

// fakeOutbox records enqueued event kinds.
type fakeOutbox struct{ events []string }

func (o *fakeOutbox) Enqueue(ctx context.Context, kind string, _, _ *uuid.UUID, _ any) error {
	o.events = append(o.events, kind)
	return nil
}

// ============================ helpers ============================

type kit struct {
	repo *fakeRepo
	pub  *fakePublisher
	out  *fakeOutbox
	svc  *service
}

func newKit(entitled bool, visionFail bool) kit {
	repo := newFakeRepo()
	pub := &fakePublisher{}
	out := &fakeOutbox{}
	svc := NewService(repo, fakeVision{fail: visionFail}, fakeGate{on: entitled}, pub, out, "NGN", testLog)
	return kit{repo: repo, pub: pub, out: out, svc: svc}
}

func assertOk[T any](t *testing.T, r httpx.ServiceResult[T], want codes.Code) {
	t.Helper()
	if !r.IsOk() {
		t.Fatalf("expected ok %s, got failure %s", want.Identity, r.Failure().Code.Identity)
	}
	if got := r.SuccessCode().Identity; got != want.Identity {
		t.Fatalf("code = %s, want %s", got, want.Identity)
	}
}
func assertFail[T any](t *testing.T, r httpx.ServiceResult[T], want codes.Code) {
	t.Helper()
	if r.IsOk() {
		t.Fatalf("expected failure %s, got ok", want.Identity)
	}
	if got := r.Failure().Code.Identity; got != want.Identity {
		t.Fatalf("code = %s, want %s", got, want.Identity)
	}
}

// ============================ tests ============================

func TestCreateJob_GatedWhenNotEntitled(t *testing.T) {
	k := newKit(false, false)
	assertFail(t, k.svc.CreateJob(context.Background(), uuid.New(), CreateJobReq{ImageRefs: []string{"img1"}}), CodeFeatureLocked)
}

func TestCreateJob_NoImages(t *testing.T) {
	k := newKit(true, false)
	assertFail(t, k.svc.CreateJob(context.Background(), uuid.New(), CreateJobReq{}), CodeNoImages)
}

func TestCreateJob_ExtractsToReview(t *testing.T) {
	ctx := context.Background()
	k := newKit(true, false)
	res := k.svc.CreateJob(ctx, uuid.New(), CreateJobReq{ImageRefs: []string{"img1"}})
	assertOk(t, res, CodeJobCreated)
	v := res.Value()
	if v.Status != StatusReview {
		t.Fatalf("status = %s, want review", v.Status)
	}
	// the mock vision returns 2 dishes under one "Scanned menu" category
	if len(v.Extracted) != 1 || len(v.Extracted[0].Dishes) != 2 {
		t.Fatalf("extracted shape = %+v", v.Extracted)
	}
	// an extracted event fired
	if len(k.out.events) != 1 || k.out.events[0] != EventJobExtracted {
		t.Fatalf("events = %v, want [%s]", k.out.events, EventJobExtracted)
	}
}

func TestCreateJob_ExtractFailureFlipsFailed(t *testing.T) {
	ctx := context.Background()
	k := newKit(true, true) // vision fails
	res := k.svc.CreateJob(ctx, uuid.New(), CreateJobReq{ImageRefs: []string{"img1"}})
	assertFail(t, res, CodeExtractFailed)
	// the job is persisted as failed, and a failed event fired
	var failed int
	for _, j := range k.repo.jobs {
		if j.Status == StatusFailed {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("failed jobs = %d, want 1", failed)
	}
	if len(k.out.events) != 1 || k.out.events[0] != EventJobFailed {
		t.Fatalf("events = %v, want [%s]", k.out.events, EventJobFailed)
	}
}

func TestPublish(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()

	t.Run("publishes selected dishes into the menu", func(t *testing.T) {
		k := newKit(true, false)
		created := k.svc.CreateJob(ctx, biz, CreateJobReq{ImageRefs: []string{"img1"}})
		id := created.Value().ID
		// publish both extracted dishes, overriding one price
		override := int64(999900)
		res := k.svc.Publish(ctx, biz, id, PublishReq{Selections: []Selection{
			{CategoryIndex: 0, DishIndex: 0},
			{CategoryIndex: 0, DishIndex: 1, PriceOverride: &override},
		}})
		assertOk(t, res, CodePublished)
		if res.Value().Status != StatusPublished {
			t.Fatalf("status = %s, want published", res.Value().Status)
		}
		if len(res.Value().PublishedItemIDs) != 2 {
			t.Fatalf("published ids = %d, want 2", len(res.Value().PublishedItemIDs))
		}
		if k.pub.groups != 1 || k.pub.categories != 1 || len(k.pub.items) != 2 {
			t.Fatalf("publisher calls groups=%d cats=%d items=%d", k.pub.groups, k.pub.categories, len(k.pub.items))
		}
		// a published event fired (after the extract event)
		if got := k.out.events; len(got) != 2 || got[1] != EventJobPublished {
			t.Fatalf("events = %v, want [...,%s]", got, EventJobPublished)
		}
	})

	t.Run("empty selection rejected", func(t *testing.T) {
		k := newKit(true, false)
		created := k.svc.CreateJob(ctx, biz, CreateJobReq{ImageRefs: []string{"img1"}})
		assertFail(t, k.svc.Publish(ctx, biz, created.Value().ID, PublishReq{}), CodeNoneSelected)
	})

	t.Run("publish twice rejected", func(t *testing.T) {
		k := newKit(true, false)
		created := k.svc.CreateJob(ctx, biz, CreateJobReq{ImageRefs: []string{"img1"}})
		id := created.Value().ID
		k.svc.Publish(ctx, biz, id, PublishReq{Selections: []Selection{{CategoryIndex: 0, DishIndex: 0}}})
		assertFail(t, k.svc.Publish(ctx, biz, id, PublishReq{Selections: []Selection{{CategoryIndex: 0, DishIndex: 0}}}), CodeAlreadyPublished)
	})

	t.Run("unknown job", func(t *testing.T) {
		k := newKit(true, false)
		assertFail(t, k.svc.Publish(ctx, biz, uuid.NewString(), PublishReq{Selections: []Selection{{}}}), CodeJobNotFound)
	})

	t.Run("gated when not entitled", func(t *testing.T) {
		k := newKit(false, false)
		assertFail(t, k.svc.Publish(ctx, biz, uuid.NewString(), PublishReq{Selections: []Selection{{}}}), CodeFeatureLocked)
	})

	t.Run("stale selection index is skipped, not fatal", func(t *testing.T) {
		k := newKit(true, false)
		created := k.svc.CreateJob(ctx, biz, CreateJobReq{ImageRefs: []string{"img1"}})
		res := k.svc.Publish(ctx, biz, created.Value().ID, PublishReq{Selections: []Selection{
			{CategoryIndex: 0, DishIndex: 0},
			{CategoryIndex: 9, DishIndex: 9}, // out of range → skipped
		}})
		assertOk(t, res, CodePublished)
		if len(res.Value().PublishedItemIDs) != 1 {
			t.Fatalf("published ids = %d, want 1 (bad index skipped)", len(res.Value().PublishedItemIDs))
		}
	})
}

func TestListJobs(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()
	k := newKit(true, false)
	k.svc.CreateJob(ctx, biz, CreateJobReq{ImageRefs: []string{"img1"}})
	k.svc.CreateJob(ctx, biz, CreateJobReq{ImageRefs: []string{"img2"}})
	res := k.svc.ListJobs(ctx, biz)
	assertOk(t, res, CodeJobList)
	if len(res.Value()) != 2 {
		t.Fatalf("jobs = %d, want 2", len(res.Value()))
	}
}

func TestCodesDistinct(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range []codes.Code{
		CodeJobCreated, CodeJobDetail, CodeJobList, CodePublished, CodeValidation, CodeNoImages,
		CodeNoneSelected, CodeFeatureLocked, CodeJobNotFound, CodeNotReviewable, CodeAlreadyPublished,
		CodeExtractFailed, CodePublishFailed, CodePersist,
	} {
		if seen[c.Identity] {
			t.Fatalf("duplicate code identity %s", c.Identity)
		}
		seen[c.Identity] = true
	}
}

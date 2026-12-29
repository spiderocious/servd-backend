package aisnap

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"servd/backend/internal/platform/ai"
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

// fakeAI is the AIExtractor seam (the platform AIService in prod). It returns a scripted extraction or
// error — the service under test never sees a raw/invalid payload (AIService owns validation+retry),
// so the fake returns already-validated dishes or a terminal error (e.g. *ai.ErrExhausted).
type fakeAI struct {
	dishes  []ai.Dish
	second  []ai.Dish // when set, the 2nd+ call (the verification read) returns these instead
	notMenu bool
	err     error
	calls   int
}

func (f *fakeAI) ExtractMenu(ctx context.Context, req providers.MenuExtractRequest) (ai.MenuExtraction, error) {
	f.calls++
	if f.err != nil {
		return ai.MenuExtraction{}, f.err
	}
	if f.notMenu {
		return ai.MenuExtraction{NotMenu: true, NotMenuReason: "a plate of food"}, nil
	}
	if f.calls > 1 && f.second != nil {
		return ai.MenuExtraction{Dishes: f.second, Model: "fake"}, nil
	}
	return ai.MenuExtraction{Dishes: f.dishes, Model: "fake"}, nil
}

// twoDishes mirrors what the mock AIService yields, so the publish/extract assertions are stable.
func twoDishes() []ai.Dish {
	return []ai.Dish{
		{Name: "Jollof Rice", PriceMinor: 350000, Confidence: 0.94},
		{Name: "Peppersoup", PriceMinor: 500000, Confidence: 0.88},
	}
}

// fakeQueue records pushed extraction jobs (the async signal). The tests drain it by handing the
// recorded job straight to RunExtraction — simulating the worker consumer.
type fakeQueue struct {
	pushed []ExtractionJob
	err    error
}

func (q *fakeQueue) Push(ctx context.Context, payload any) error {
	if q.err != nil {
		return q.err
	}
	if j, ok := payload.(ExtractionJob); ok {
		q.pushed = append(q.pushed, j)
	}
	return nil
}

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

func (p *fakePublisher) EnsureGroup(ctx context.Context, businessID uuid.UUID, branchID, groupID *uuid.UUID, _ string) (uuid.UUID, error) {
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
	repo  *fakeRepo
	ai    *fakeAI
	queue *fakeQueue
	pub   *fakePublisher
	out   *fakeOutbox
	svc   *service
}

type kitOpt struct {
	entitled   bool
	aiErr      error
	queueErr   error
}

func newKit(o kitOpt) kit {
	repo := newFakeRepo()
	pub := &fakePublisher{}
	out := &fakeOutbox{}
	fai := &fakeAI{dishes: twoDishes(), err: o.aiErr}
	q := &fakeQueue{err: o.queueErr}
	svc := NewService(repo, fai, q, fakeGate{on: o.entitled}, pub, out, "NGN", testLog).WithVerifyPrices(false)
	return kit{repo: repo, ai: fai, queue: q, pub: pub, out: out, svc: svc}
}

// createAndRun does the full async round-trip the way the worker would: CreateJob enqueues, then the
// recorded queue job is handed to RunExtraction to reach `review`. Returns the job id.
func (k kit) createAndRun(t *testing.T, biz uuid.UUID) string {
	t.Helper()
	created := k.svc.CreateJob(context.Background(), biz, CreateJobReq{ImageRefs: []string{"img1"}})
	if !created.IsOk() {
		t.Fatalf("create failed: %s", created.Failure().Code.Identity)
	}
	if len(k.queue.pushed) == 0 {
		t.Fatalf("CreateJob did not enqueue")
	}
	job := k.queue.pushed[len(k.queue.pushed)-1]
	if err := k.svc.RunExtraction(context.Background(), job); err != nil {
		t.Fatalf("RunExtraction: %v", err)
	}
	return created.Value().ID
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
	k := newKit(kitOpt{entitled: false})
	assertFail(t, k.svc.CreateJob(context.Background(), uuid.New(), CreateJobReq{ImageRefs: []string{"img1"}}), CodeFeatureLocked)
}

func TestCreateJob_NoImages(t *testing.T) {
	k := newKit(kitOpt{entitled: true})
	assertFail(t, k.svc.CreateJob(context.Background(), uuid.New(), CreateJobReq{}), CodeNoImages)
}

// RFC-002: CreateJob is now ASYNC — it enqueues and returns `extracting`/CodeJobQueued WITHOUT calling
// the AI provider in the request path. No extracted event fires yet (that's the worker's job).
func TestCreateJob_EnqueuesAndReturnsExtracting(t *testing.T) {
	k := newKit(kitOpt{entitled: true})
	res := k.svc.CreateJob(context.Background(), uuid.New(), CreateJobReq{ImageRefs: []string{"img1"}})
	assertOk(t, res, CodeJobQueued)
	if res.Value().Status != StatusExtracting {
		t.Fatalf("status = %s, want extracting", res.Value().Status)
	}
	if len(k.queue.pushed) != 1 {
		t.Fatalf("want exactly one enqueue, got %d", len(k.queue.pushed))
	}
	if k.ai.calls != 0 {
		t.Fatalf("AI provider must NOT be called in the request path, got %d calls", k.ai.calls)
	}
	if len(k.out.events) != 0 {
		t.Fatalf("no event should fire on enqueue, got %v", k.out.events)
	}
}

// A failed enqueue fails the job up front (CodeExtractFailed) rather than leaving it stuck extracting.
func TestCreateJob_EnqueueFailureFailsJob(t *testing.T) {
	k := newKit(kitOpt{entitled: true, queueErr: errors.New("redis down")})
	res := k.svc.CreateJob(context.Background(), uuid.New(), CreateJobReq{ImageRefs: []string{"img1"}})
	assertFail(t, res, CodeExtractFailed)
	var failed int
	for _, j := range k.repo.jobs {
		if j.Status == StatusFailed {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("failed jobs = %d, want 1", failed)
	}
}

// The worker path: RunExtraction drains a queued job → review, with the two dishes folded into one
// "Scanned menu" category, and emits the extracted event.
func TestRunExtraction_ToReview(t *testing.T) {
	k := newKit(kitOpt{entitled: true})
	biz := uuid.New()
	id := k.createAndRun(t, biz)

	job := k.repo.jobs[id]
	if job.Status != StatusReview {
		t.Fatalf("status = %s, want review", job.Status)
	}
	if len(job.Extracted) != 1 || len(job.Extracted[0].Dishes) != 2 {
		t.Fatalf("extracted shape = %+v", job.Extracted)
	}
	if len(k.out.events) != 1 || k.out.events[0] != EventJobExtracted {
		t.Fatalf("events = %v, want [%s]", k.out.events, EventJobExtracted)
	}
	if k.ai.calls != 1 {
		t.Fatalf("AI should be called once in the worker path, got %d", k.ai.calls)
	}
}

// Retry-exhaustion (the model couldn't produce valid output 3×) flips the job to failed with the
// DISTINCT CodeExtractExhausted identity and a failed event.
func TestRunExtraction_ExhaustedFlipsFailed(t *testing.T) {
	exhausted := &ai.ErrExhausted{Attempts: 3, Last: errors.New("validation: no dishes")}
	k := newKit(kitOpt{entitled: true, aiErr: exhausted})
	biz := uuid.New()

	created := k.svc.CreateJob(context.Background(), biz, CreateJobReq{ImageRefs: []string{"img1"}})
	assertOk(t, created, CodeJobQueued)
	job := k.queue.pushed[0]
	if err := k.svc.RunExtraction(context.Background(), job); err != nil {
		t.Fatalf("RunExtraction returned err (should mark failed, not error): %v", err)
	}

	stored := k.repo.jobs[created.Value().ID]
	if stored.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", stored.Status)
	}
	if stored.FailureReason == "" {
		t.Fatalf("failed job should carry a reason")
	}
	if len(k.out.events) != 1 || k.out.events[0] != EventJobFailed {
		t.Fatalf("events = %v, want [%s]", k.out.events, EventJobFailed)
	}
}

// A generic (non-exhausted) extraction error also fails the job — the worker never dies on it.
func TestRunExtraction_GenericErrorFailsJob(t *testing.T) {
	k := newKit(kitOpt{entitled: true, aiErr: errors.New("boom")})
	biz := uuid.New()
	created := k.svc.CreateJob(context.Background(), biz, CreateJobReq{ImageRefs: []string{"img1"}})
	job := k.queue.pushed[0]
	if err := k.svc.RunExtraction(context.Background(), job); err != nil {
		t.Fatalf("RunExtraction should mark failed, not error: %v", err)
	}
	if k.repo.jobs[created.Value().ID].Status != StatusFailed {
		t.Fatalf("job should be failed")
	}
}

// A duplicate queue signal for a job already past `extracting` is a no-op (no re-extract).
func TestRunExtraction_DuplicateSignalNoop(t *testing.T) {
	k := newKit(kitOpt{entitled: true})
	biz := uuid.New()
	id := k.createAndRun(t, biz)
	callsAfterFirst := k.ai.calls

	// replay the same queue job — the job is already in review, so nothing re-runs.
	if err := k.svc.RunExtraction(context.Background(), k.queue.pushed[0]); err != nil {
		t.Fatalf("duplicate RunExtraction: %v", err)
	}
	if k.ai.calls != callsAfterFirst {
		t.Fatalf("duplicate signal re-extracted (calls %d → %d)", callsAfterFirst, k.ai.calls)
	}
	if k.repo.jobs[id].Status != StatusReview {
		t.Fatalf("status should still be review")
	}
}

func TestPublish(t *testing.T) {
	ctx := context.Background()
	biz := uuid.New()

	t.Run("publishes selected dishes into the menu", func(t *testing.T) {
		k := newKit(kitOpt{entitled: true})
		id := k.createAndRun(t, biz)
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
		// extracted (from RunExtraction) then published.
		if got := k.out.events; len(got) != 2 || got[0] != EventJobExtracted || got[1] != EventJobPublished {
			t.Fatalf("events = %v, want [%s,%s]", got, EventJobExtracted, EventJobPublished)
		}
	})

	t.Run("empty selection rejected", func(t *testing.T) {
		k := newKit(kitOpt{entitled: true})
		id := k.createAndRun(t, biz)
		assertFail(t, k.svc.Publish(ctx, biz, id, PublishReq{}), CodeNoneSelected)
	})

	t.Run("publish before review (still extracting) is not reviewable", func(t *testing.T) {
		k := newKit(kitOpt{entitled: true})
		created := k.svc.CreateJob(ctx, biz, CreateJobReq{ImageRefs: []string{"img1"}})
		// NOT drained → still `extracting`
		assertFail(t, k.svc.Publish(ctx, biz, created.Value().ID, PublishReq{Selections: []Selection{{CategoryIndex: 0, DishIndex: 0}}}), CodeNotReviewable)
	})

	t.Run("publish twice rejected", func(t *testing.T) {
		k := newKit(kitOpt{entitled: true})
		id := k.createAndRun(t, biz)
		k.svc.Publish(ctx, biz, id, PublishReq{Selections: []Selection{{CategoryIndex: 0, DishIndex: 0}}})
		assertFail(t, k.svc.Publish(ctx, biz, id, PublishReq{Selections: []Selection{{CategoryIndex: 0, DishIndex: 0}}}), CodeAlreadyPublished)
	})

	t.Run("unknown job", func(t *testing.T) {
		k := newKit(kitOpt{entitled: true})
		assertFail(t, k.svc.Publish(ctx, biz, uuid.NewString(), PublishReq{Selections: []Selection{{}}}), CodeJobNotFound)
	})

	t.Run("gated when not entitled", func(t *testing.T) {
		k := newKit(kitOpt{entitled: false})
		assertFail(t, k.svc.Publish(ctx, biz, uuid.NewString(), PublishReq{Selections: []Selection{{}}}), CodeFeatureLocked)
	})

	t.Run("stale selection index is skipped, not fatal", func(t *testing.T) {
		k := newKit(kitOpt{entitled: true})
		id := k.createAndRun(t, biz)
		res := k.svc.Publish(ctx, biz, id, PublishReq{Selections: []Selection{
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
	k := newKit(kitOpt{entitled: true})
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
		CodeJobCreated, CodeJobQueued, CodeJobDetail, CodeJobList, CodePublished, CodeValidation, CodeNoImages,
		CodeNoneSelected, CodeFeatureLocked, CodeJobNotFound, CodeNotReviewable, CodeAlreadyPublished,
		CodeExtractFailed, CodeExtractExhausted, CodePublishFailed, CodePersist,
	} {
		if seen[c.Identity] {
			t.Fatalf("duplicate code identity %s", c.Identity)
		}
		seen[c.Identity] = true
	}
}

// A photo that is not a menu fails the job with the specific CodeNotAMenu trail — never invented dishes.
func TestRunExtraction_NotAMenuFailsJob(t *testing.T) {
	k := newKit(kitOpt{entitled: true})
	k.ai.notMenu = true
	id := k.createAndRun(t, uuid.New())
	job := k.repo.jobs[id]
	if job.Status != StatusFailed || len(job.Extracted) != 0 {
		t.Fatalf("status=%s extracted=%d, want failed/0", job.Status, len(job.Extracted))
	}
}

// Sections become real categories, and a dish whose price differs between the two reads is flagged.
func TestExtract_SectionsAndPriceVerification(t *testing.T) {
	k := newKit(kitOpt{entitled: true})
	k.svc.WithVerifyPrices(true)
	k.ai.dishes = []ai.Dish{
		{Name: "Catfish", PriceMinor: 650000, Confidence: 0.9, Category: "Mains"},
		{Name: "Chapman", PriceMinor: 200000, Confidence: 0.9, Category: "Drinks"},
	}
	k.ai.second = []ai.Dish{
		{Name: "catfish", PriceMinor: 850000, Confidence: 0.9, Category: "Mains"},
		{Name: "Chapman", PriceMinor: 200000, Confidence: 0.9, Category: "Drinks"},
	}
	id := k.createAndRun(t, uuid.New())
	job := k.repo.jobs[id]
	if len(job.Extracted) != 2 || job.Extracted[0].Name != "Mains" || job.Extracted[1].Name != "Drinks" {
		t.Fatalf("categories = %+v", job.Extracted)
	}
	cat := job.Extracted[0].Dishes[0]
	if !hasFlag(cat.Flags, "price_unverified") || cat.Confidence > 0.4 {
		t.Fatalf("mismatched price not flagged: %+v", cat)
	}
	if hasFlag(job.Extracted[1].Dishes[0].Flags, "price_unverified") {
		t.Fatalf("agreeing price wrongly flagged")
	}
}

func hasFlag(fs []string, f string) bool {
	for _, x := range fs {
		if x == f {
			return true
		}
	}
	return false
}

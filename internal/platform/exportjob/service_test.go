package exportjob

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

/* ── Fakes ──────────────────────────────────────────────────────────────────────────────────── */

// fakeRepo is an in-memory Repository.
type fakeRepo struct {
	mu    sync.Mutex
	jobs  map[uuid.UUID]*db.ExportJob
	email map[uuid.UUID]string
	names map[uuid.UUID]string
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{jobs: map[uuid.UUID]*db.ExportJob{}, email: map[uuid.UUID]string{}, names: map[uuid.UUID]string{}}
}

func (r *fakeRepo) Create(_ context.Context, businessID, requestedBy uuid.UUID, producer, kind, params string) (db.ExportJob, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j := db.ExportJob{ID: uuid.New(), BusinessID: businessID, RequestedBy: requestedBy, Producer: producer, Kind: kind, Params: params, Status: StatusQueued}
	r.jobs[j.ID] = &j
	return j, nil
}
func (r *fakeRepo) Get(_ context.Context, id, businessID uuid.UUID) (db.ExportJob, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[id]
	if !ok || j.BusinessID != businessID {
		return db.ExportJob{}, errors.New("not found")
	}
	return *j, nil
}
func (r *fakeRepo) GetForWorker(_ context.Context, id uuid.UUID) (db.ExportJob, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[id]
	if !ok {
		return db.ExportJob{}, errors.New("not found")
	}
	return *j, nil
}
func (r *fakeRepo) List(_ context.Context, businessID uuid.UUID, producer string, _ int32) ([]db.ExportJob, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []db.ExportJob
	for _, j := range r.jobs {
		if j.BusinessID == businessID && (producer == "" || j.Producer == producer) {
			out = append(out, *j)
		}
	}
	return out, nil
}
func (r *fakeRepo) MarkProcessing(_ context.Context, id uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if j := r.jobs[id]; j != nil {
		j.Status = StatusProcessing
	}
	return nil
}
func (r *fakeRepo) SetStage(_ context.Context, id uuid.UUID, stage Stage) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j := r.jobs[id]
	if j == nil || (j.Status != StatusQueued && j.Status != StatusProcessing) {
		return false, nil
	}
	j.Status, j.Stage, j.Progress = StatusProcessing, string(stage), int16(stage.Progress())
	return true, nil
}
func (r *fakeRepo) Cancel(_ context.Context, id, businessID uuid.UUID) (db.ExportJob, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j := r.jobs[id]
	if j == nil || j.BusinessID != businessID || (j.Status != StatusQueued && j.Status != StatusProcessing) {
		return db.ExportJob{}, false, nil
	}
	j.Status = StatusCancelled
	return *j, true, nil
}
func (r *fakeRepo) MarkReady(_ context.Context, id uuid.UUID, blobRef, downloadURL, contentType, filename string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if j := r.jobs[id]; j != nil && (j.Status == StatusQueued || j.Status == StatusProcessing) {
		j.Status, j.Stage, j.Progress = StatusReady, string(StageReady), 100
		j.BlobRef, j.DownloadUrl, j.ContentType, j.Filename = &blobRef, &downloadURL, &contentType, &filename
	}
	return nil
}
func (r *fakeRepo) MarkFailed(_ context.Context, id uuid.UUID, code string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if j := r.jobs[id]; j != nil && (j.Status == StatusQueued || j.Status == StatusProcessing) {
		j.Status = StatusFailed
		j.ErrorCode = &code
	}
	return nil
}
func (r *fakeRepo) RequesterEmail(_ context.Context, userID uuid.UUID) (string, bool) {
	e, ok := r.email[userID]
	return e, ok
}
func (r *fakeRepo) BusinessName(_ context.Context, businessID uuid.UUID) (string, bool) {
	n, ok := r.names[businessID]
	return n, ok
}

// fakeQueue records pushes and (for the test) runs them synchronously via a callback.
type fakeQueue struct{ pushed []EnqueuePayload }

func (q *fakeQueue) Push(_ context.Context, payload any) error {
	if p, ok := payload.(EnqueuePayload); ok {
		q.pushed = append(q.pushed, p)
	}
	return nil
}

// storageResolver adapts a BlobStorage into the StorageResolver seam.
type storageResolver struct{ s providers.BlobStorage }

func (r storageResolver) Storage(context.Context) (providers.BlobStorage, error) { return r.s, nil }

// fakeRenderer renders a fixed artifact; errOnKind forces a render failure.
type fakeRenderer struct{ errOnKind string }

func (r fakeRenderer) ValidKind(k string) bool { return k == "ok" || k == r.errOnKind }
func (r fakeRenderer) Title(string) string     { return "Test Export" }
func (r fakeRenderer) Render(_ context.Context, job Job) (Artifact, error) {
	if job.Kind == r.errOnKind {
		return Artifact{}, errors.New("boom")
	}
	return Artifact{Bytes: []byte("%PDF-1.4 fake"), ContentType: "application/pdf", Filename: "test.pdf"}, nil
}

/* ── Tests ──────────────────────────────────────────────────────────────────────────────────── */

func newEngine(t *testing.T, repo *fakeRepo, q Enqueuer, rend Renderer) *Service {
	t.Helper()
	store := providers.NewMockStorage(testLogger())
	eng := New(Deps{Repo: repo, Queue: q, Storage: storageResolver{store}})
	eng.Register("test", rend)
	return eng
}

func TestRequestThenRun_Ready(t *testing.T) {
	repo := newFakeRepo()
	biz, user := uuid.New(), uuid.New()
	repo.names[biz] = "Bukka"
	q := &fakeQueue{}
	eng := newEngine(t, repo, q, fakeRenderer{})

	res := eng.RequestExport(context.Background(), biz, user, "test", "ok", `{"range":"7d"}`)
	if !res.IsOk() {
		t.Fatalf("RequestExport failed: %s", res.Failure().Code.Identity)
	}
	if res.Value().Status != StatusQueued {
		t.Fatalf("want queued, got %s", res.Value().Status)
	}
	if len(q.pushed) != 1 {
		t.Fatalf("want 1 enqueue, got %d", len(q.pushed))
	}

	if err := eng.Run(context.Background(), q.pushed[0]); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := eng.GetExport(context.Background(), biz, q.pushed[0].JobID)
	if !got.IsOk() || got.Value().Status != StatusReady {
		t.Fatalf("want ready, got %+v", got.Value())
	}
	if got.Value().DownloadURL == nil || *got.Value().DownloadURL == "" {
		t.Fatal("ready job must carry a download URL")
	}
}

func TestRun_RenderFailure_MarksFailed(t *testing.T) {
	repo := newFakeRepo()
	biz, user := uuid.New(), uuid.New()
	q := &fakeQueue{}
	eng := newEngine(t, repo, q, fakeRenderer{errOnKind: "bad"})

	res := eng.RequestExport(context.Background(), biz, user, "test", "bad", "{}")
	if !res.IsOk() {
		t.Fatalf("request: %s", res.Failure().Code.Identity)
	}
	// A render failure is recorded on the row and returns an error (so the worker logs it).
	if err := eng.Run(context.Background(), q.pushed[0]); err == nil {
		t.Fatal("expected Run to return the render error")
	}
	got := eng.GetExport(context.Background(), biz, q.pushed[0].JobID)
	if got.Value().Status != StatusFailed {
		t.Fatalf("want failed, got %s", got.Value().Status)
	}
	if got.Value().ErrorCode == nil || *got.Value().ErrorCode != CodeRender.Identity {
		t.Fatalf("want render error code, got %v", got.Value().ErrorCode)
	}
}

func TestRequest_UnknownProducer_And_BadKind(t *testing.T) {
	repo := newFakeRepo()
	eng := newEngine(t, repo, &fakeQueue{}, fakeRenderer{})
	biz, user := uuid.New(), uuid.New()

	if r := eng.RequestExport(context.Background(), biz, user, "nope", "ok", "{}"); r.IsOk() || r.Failure().Code.Identity != CodeUnknownProd.Identity {
		t.Fatalf("want unknown-producer, got %+v", r)
	}
	if r := eng.RequestExport(context.Background(), biz, user, "test", "nonsense", "{}"); r.IsOk() || r.Failure().Code.Identity != CodeBadKind.Identity {
		t.Fatalf("want bad-kind, got %+v", r)
	}
}

func TestRequest_NoQueue_Unavailable(t *testing.T) {
	eng := New(Deps{Repo: newFakeRepo()}) // no queue
	eng.Register("test", fakeRenderer{})
	r := eng.RequestExport(context.Background(), uuid.New(), uuid.New(), "test", "ok", "{}")
	if r.IsOk() || r.Failure().Code.Identity != CodeUnavailable.Identity {
		t.Fatalf("want unavailable, got %+v", r)
	}
}

func TestGet_CrossTenant_NotFound(t *testing.T) {
	repo := newFakeRepo()
	q := &fakeQueue{}
	eng := newEngine(t, repo, q, fakeRenderer{})
	biz, other, user := uuid.New(), uuid.New(), uuid.New()

	res := eng.RequestExport(context.Background(), biz, user, "test", "ok", "{}")
	id := res.Value().ID
	// Another tenant must not see it (403-equivalent: not found).
	if got := eng.GetExport(context.Background(), other, id); got.IsOk() || got.Failure().Code.Identity != CodeNotFound.Identity {
		t.Fatalf("cross-tenant get must be not-found, got %+v", got)
	}
}

// stagedRenderer reports stages and can be cancelled mid-render via the hook.
type stagedRenderer struct{ onProcessing func() }

func (stagedRenderer) ValidKind(k string) bool { return k == "ok" }
func (stagedRenderer) Title(string) string     { return "Staged" }
func (r stagedRenderer) Render(ctx context.Context, job Job) (Artifact, error) {
	if r.onProcessing != nil {
		r.onProcessing()
	}
	if err := job.Report(ctx, StageProcessing); err != nil {
		return Artifact{}, err
	}
	if err := job.Report(ctx, StageGenerating); err != nil {
		return Artifact{}, err
	}
	return Artifact{Bytes: []byte("%PDF"), ContentType: "application/pdf", Filename: "s.pdf"}, nil
}

func TestRun_ReadyJobReportsFullProgress(t *testing.T) {
	repo := newFakeRepo()
	biz, user := uuid.New(), uuid.New()
	q := &fakeQueue{}
	eng := newEngine(t, repo, q, stagedRenderer{})
	eng.RequestExport(context.Background(), biz, user, "test", "ok", "{}")
	if err := eng.Run(context.Background(), q.pushed[0]); err != nil {
		t.Fatal(err)
	}
	v := eng.GetExport(context.Background(), biz, q.pushed[0].JobID).Value()
	if v.Status != StatusReady || v.Stage != string(StageReady) || v.Progress != 100 {
		t.Fatalf("want ready/ready/100, got %s/%s/%d", v.Status, v.Stage, v.Progress)
	}
}

func TestCancel_Queued_WorkerSkips(t *testing.T) {
	repo := newFakeRepo()
	biz, user := uuid.New(), uuid.New()
	q := &fakeQueue{}
	eng := newEngine(t, repo, q, stagedRenderer{})
	id := eng.RequestExport(context.Background(), biz, user, "test", "ok", "{}").Value().ID

	res := eng.CancelExport(context.Background(), biz, id)
	if !res.IsOk() || res.Value().Status != StatusCancelled {
		t.Fatalf("want cancelled, got %+v", res)
	}
	if err := eng.Run(context.Background(), q.pushed[0]); err != nil {
		t.Fatalf("worker must skip a cancelled job quietly, got %v", err)
	}
	if v := eng.GetExport(context.Background(), biz, id).Value(); v.Status != StatusCancelled || v.DownloadURL != nil {
		t.Fatalf("cancelled job must stay cancelled with no download, got %+v", v)
	}
}

func TestCancel_MidRender_StopsAndStaysCancelled(t *testing.T) {
	repo := newFakeRepo()
	biz, user := uuid.New(), uuid.New()
	q := &fakeQueue{}
	var eng *Service
	var id string
	eng = newEngine(t, repo, q, stagedRenderer{onProcessing: func() { eng.CancelExport(context.Background(), biz, id) }})
	id = eng.RequestExport(context.Background(), biz, user, "test", "ok", "{}").Value().ID

	if err := eng.Run(context.Background(), q.pushed[0]); err != nil {
		t.Fatalf("cancel mid-render is not a worker error, got %v", err)
	}
	if v := eng.GetExport(context.Background(), biz, id).Value(); v.Status != StatusCancelled || v.DownloadURL != nil {
		t.Fatalf("want cancelled with no download, got %+v", v)
	}
}

func TestCancel_AfterReady_IsNoOp_And_CrossTenantNotFound(t *testing.T) {
	repo := newFakeRepo()
	biz, other, user := uuid.New(), uuid.New(), uuid.New()
	q := &fakeQueue{}
	eng := newEngine(t, repo, q, stagedRenderer{})
	id := eng.RequestExport(context.Background(), biz, user, "test", "ok", "{}").Value().ID
	_ = eng.Run(context.Background(), q.pushed[0])

	if r := eng.CancelExport(context.Background(), biz, id); !r.IsOk() || r.Value().Status != StatusReady {
		t.Fatalf("cancelling a ready job must return it unchanged, got %+v", r)
	}
	if r := eng.CancelExport(context.Background(), other, id); r.IsOk() {
		t.Fatal("cross-tenant cancel must be not-found")
	}
}

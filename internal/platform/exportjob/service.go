package exportjob

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// JobView is the poll/list wire shape (producer-agnostic).
type JobView struct {
	ID          string  `json:"id"`
	Producer    string  `json:"producer"`
	Kind        string  `json:"kind"`
	Title       string  `json:"title"`
	Status      string  `json:"status"`   // queued | processing | ready | failed | cancelled
	Stage       string  `json:"stage"`    // queued | retrieving | processing | generating | finalizing | ready
	Progress    int32   `json:"progress"` // 0–100, drives the progress bar
	ContentType *string `json:"contentType"`
	Filename    *string `json:"filename"`
	DownloadURL *string `json:"downloadUrl"`
	ErrorCode   *string `json:"errorCode"`
	RequestedAt string  `json:"requestedAt"`
	CompletedAt *string `json:"completedAt"`
}

// Deps configure the engine. Storage + Mailer are the global registry selection; Queue is the work
// queue the api pushes to and the worker pops.
type Deps struct {
	Repo    Repository
	Queue   Enqueuer        // nil ⇒ export endpoints return "unavailable" (degrades cleanly)
	Storage StorageResolver // worker-time PutObject + PresignDownload
	Mailer  MailResolver    // "ready" email (optional)
	BaseURL string          // a human link in the email (download_url is the real file)
	Log     *slog.Logger
	Now     func() time.Time
}

// Service is the engine. It is safe for concurrent use; Register is expected at composition time
// (before the worker starts popping), so the renderer map is not locked.
type Service struct {
	deps      Deps
	renderers map[string]Renderer
}

// New builds the engine. Call Register for each producer before the worker runs.
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{deps: d, renderers: map[string]Renderer{}}
}

// Register wires a producer's Renderer under its key (e.g. "report"). Idempotent-overwrite: the last
// registration for a key wins. Call at composition time.
func (s *Service) Register(producer string, r Renderer) { s.renderers[producer] = r }

func (s *Service) titleOf(producer, kind string) string {
	if r, ok := s.renderers[producer]; ok {
		return r.Title(kind)
	}
	return "Export"
}

func (s *Service) toView(j db.ExportJob) JobView {
	v := JobView{
		ID:          j.ID.String(),
		Producer:    j.Producer,
		Kind:        j.Kind,
		Title:       s.titleOf(j.Producer, j.Kind),
		Status:      j.Status,
		Stage:       j.Stage,
		Progress:    int32(j.Progress),
		ContentType: j.ContentType,
		Filename:    j.Filename,
		DownloadURL: j.DownloadUrl,
		ErrorCode:   j.ErrorCode,
		RequestedAt: j.RequestedAt.UTC().Format(time.RFC3339),
	}
	if j.CompletedAt != nil {
		c := j.CompletedAt.UTC().Format(time.RFC3339)
		v.CompletedAt = &c
	}
	return v
}

// --- request-time: enqueue --------------------------------------------------------------------

// RequestExport validates the producer+kind, records a queued job, pushes it onto the queue, and
// returns the job view (202). params is the producer's render inputs as JSON (opaque to the engine).
func (s *Service) RequestExport(ctx context.Context, businessID, requestedBy uuid.UUID, producer, kind, params string) httpx.ServiceResult[JobView] {
	if s.deps.Queue == nil {
		return httpx.Err[JobView](httpx.NewFailure(CodeUnavailable))
	}
	r, ok := s.renderers[producer]
	if !ok {
		return httpx.Err[JobView](httpx.NewFailure(CodeUnknownProd).WithDiagnostic("producer=" + producer))
	}
	if !r.ValidKind(kind) {
		return httpx.Err[JobView](httpx.NewFailure(CodeBadKind).WithDiagnostic("kind=" + kind))
	}
	if params == "" {
		params = "{}"
	}

	row, err := s.deps.Repo.Create(ctx, businessID, requestedBy, producer, kind, params)
	if err != nil {
		return httpx.Err[JobView](httpx.NewFailure(CodePersist).WithDiagnostic(err.Error()))
	}
	if err := s.deps.Queue.Push(ctx, EnqueuePayload{JobID: row.ID.String()}); err != nil {
		// The row stays 'queued'; a requeue can pick it up, but surface the failure now.
		return httpx.Err[JobView](httpx.NewFailure(CodeEnqueue).WithDiagnostic(err.Error()))
	}
	return httpx.Ok(s.toView(row), CodeQueued)
}

// GetExport returns one job (tenant-scoped; a cross-tenant id yields no row → not found).
func (s *Service) GetExport(ctx context.Context, businessID uuid.UUID, id string) httpx.ServiceResult[JobView] {
	jobID, err := uuid.Parse(id)
	if err != nil {
		return httpx.Err[JobView](httpx.NewFailure(CodeNotFound))
	}
	row, err := s.deps.Repo.Get(ctx, jobID, businessID)
	if err != nil {
		return httpx.Err[JobView](httpx.NewFailure(CodeNotFound))
	}
	return httpx.Ok(s.toView(row), CodeDetail)
}

// CancelExport aborts a queued/processing export (tenant-scoped). The worker notices at its next stage
// and abandons the job; a late-finishing render can't flip it back to ready. Cancelling a job that is
// already finished is a no-op that returns it as it is (idempotent — the client may race the worker).
func (s *Service) CancelExport(ctx context.Context, businessID uuid.UUID, id string) httpx.ServiceResult[JobView] {
	jobID, err := uuid.Parse(id)
	if err != nil {
		return httpx.Err[JobView](httpx.NewFailure(CodeNotFound))
	}
	row, cancelled, err := s.deps.Repo.Cancel(ctx, jobID, businessID)
	if err != nil {
		return httpx.Err[JobView](httpx.NewFailure(CodePersist).WithDiagnostic(err.Error()))
	}
	if !cancelled {
		current, gerr := s.deps.Repo.Get(ctx, jobID, businessID)
		if gerr != nil {
			return httpx.Err[JobView](httpx.NewFailure(CodeNotFound))
		}
		return httpx.Ok(s.toView(current), CodeDetail)
	}
	return httpx.Ok(s.toView(row), CodeDetail)
}

// ListExports returns a business's recent jobs, newest first. producer = "" lists all; otherwise
// narrows to one (so a feature's screen can show only its own exports).
func (s *Service) ListExports(ctx context.Context, businessID uuid.UUID, producer string, limit int) httpx.ServiceResult[[]JobView] {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	rows, err := s.deps.Repo.List(ctx, businessID, producer, int32(limit))
	if err != nil {
		return httpx.Err[[]JobView](httpx.NewFailure(CodePersist).WithDiagnostic(err.Error()))
	}
	out := make([]JobView, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.toView(r))
	}
	return httpx.Ok(out, CodeList)
}

// --- worker-time: render ----------------------------------------------------------------------

// Run is the worker consumer. It loads the job, resolves the producer's Renderer, renders the
// artifact, stores it, presigns a download URL, marks the row ready, and emails the requester. It
// returns an error only for retriable infrastructure faults; a render/data problem is recorded on the
// row (status 'failed') and returns nil, so the client's poll surfaces the error without a requeue.
func (s *Service) Run(ctx context.Context, payload EnqueuePayload) error {
	jobID, err := uuid.Parse(payload.JobID)
	if err != nil {
		return fmt.Errorf("export: bad job id %q: %w", payload.JobID, err)
	}
	row, err := s.deps.Repo.GetForWorker(ctx, jobID)
	if err != nil {
		return fmt.Errorf("export: load job: %w", err)
	}
	if row.Status == StatusCancelled {
		return nil // cancelled while queued — nothing to do
	}
	r, ok := s.renderers[row.Producer]
	if !ok {
		s.fail(ctx, jobID, CodeUnknownProd.Identity)
		return fmt.Errorf("export: no renderer for producer %q", row.Producer)
	}
	if s.deps.Storage == nil {
		return fmt.Errorf("export: storage not configured")
	}
	store, err := s.deps.Storage.Storage(ctx)
	if err != nil {
		return fmt.Errorf("export: resolve storage: %w", err)
	}

	_ = s.deps.Repo.MarkProcessing(ctx, jobID)

	bizName, _ := s.deps.Repo.BusinessName(ctx, row.BusinessID)
	art, rerr := r.Render(ctx, Job{
		ID:           row.ID,
		BusinessID:   row.BusinessID,
		RequestedBy:  row.RequestedBy,
		BusinessName: bizName,
		Kind:         row.Kind,
		Params:       row.Params,
		Report: func(ctx context.Context, stage Stage) error {
			return s.advance(ctx, jobID, stage)
		},
	})
	if errors.Is(rerr, ErrCancelled) {
		return nil // owner cancelled mid-render; the row is already 'cancelled'
	}
	if rerr != nil {
		s.fail(ctx, jobID, CodeRender.Identity)
		return fmt.Errorf("export: render: %w", rerr)
	}

	// Last cancel checkpoint before the artifact is stored (and before it can be downloaded).
	if err := s.advance(ctx, jobID, StageFinalizing); errors.Is(err, ErrCancelled) {
		return nil
	}

	ref := fmt.Sprintf("exports/%s/%s/%s", row.Producer, row.BusinessID.String(), row.ID.String())
	if err := store.PutObject(ctx, ref, art.ContentType, art.Bytes); err != nil {
		s.fail(ctx, jobID, CodeStore.Identity)
		return fmt.Errorf("export: store: %w", err)
	}
	url, err := store.PresignDownload(ctx, ref, DownloadTTL)
	if err != nil {
		s.fail(ctx, jobID, CodeStore.Identity)
		return fmt.Errorf("export: presign: %w", err)
	}
	if err := s.deps.Repo.MarkReady(ctx, jobID, ref, url, art.ContentType, art.Filename); err != nil {
		return fmt.Errorf("export: mark ready: %w", err)
	}

	// Only email if the job really became ready (a cancel can land between finalizing and mark-ready).
	if cur, gerr := s.deps.Repo.GetForWorker(ctx, jobID); gerr == nil && cur.Status == StatusReady {
		s.emailReady(ctx, row, r.Title(row.Kind), url)
	}
	return nil
}

// advance moves a live job to stage; ErrCancelled if it is no longer queued/processing.
func (s *Service) advance(ctx context.Context, jobID uuid.UUID, stage Stage) error {
	ok, err := s.deps.Repo.SetStage(ctx, jobID, stage)
	if err != nil {
		return fmt.Errorf("export: set stage %s: %w", stage, err)
	}
	if !ok {
		return ErrCancelled
	}
	return nil
}

func (s *Service) fail(ctx context.Context, jobID uuid.UUID, code string) {
	_ = s.deps.Repo.MarkFailed(ctx, jobID, code)
}

// emailReady sends a best-effort "your file is ready" email with the download link. A send failure
// never fails the job (the row is already 'ready'; the client also sees it on poll).
func (s *Service) emailReady(ctx context.Context, row db.ExportJob, title, url string) {
	if s.deps.Mailer == nil {
		return
	}
	email, ok := s.deps.Repo.RequesterEmail(ctx, row.RequestedBy)
	if !ok || email == "" {
		return
	}
	mailer, err := s.deps.Mailer.Email(ctx)
	if err != nil {
		return
	}
	_ = mailer.SendEmail(ctx, providers.Email{
		To:      []string{email},
		Subject: title + " is ready",
		HTML:    readyHTML(title, url),
		Text:    fmt.Sprintf("Your %s is ready. Download it here: %s", title, url),
	})
}

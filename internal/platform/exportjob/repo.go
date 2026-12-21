package exportjob

import (
	"context"
	"errors"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Repository persists export jobs. Backed by sqlc over the shared pool.
type Repository interface {
	Create(ctx context.Context, businessID, requestedBy uuid.UUID, producer, kind, params string) (db.ExportJob, error)
	Get(ctx context.Context, id, businessID uuid.UUID) (db.ExportJob, error)
	GetForWorker(ctx context.Context, id uuid.UUID) (db.ExportJob, error)
	List(ctx context.Context, businessID uuid.UUID, producer string, limit int32) ([]db.ExportJob, error)
	MarkProcessing(ctx context.Context, id uuid.UUID) error
	// SetStage advances a live job; false means it is no longer queued/processing (cancelled/finished).
	SetStage(ctx context.Context, id uuid.UUID, stage Stage) (bool, error)
	// Cancel aborts a queued/processing job (tenant-scoped); ok=false if it was already finished.
	Cancel(ctx context.Context, id, businessID uuid.UUID) (db.ExportJob, bool, error)
	MarkReady(ctx context.Context, id uuid.UUID, blobRef, downloadURL, contentType, filename string) error
	MarkFailed(ctx context.Context, id uuid.UUID, errorCode string) error
	RequesterEmail(ctx context.Context, userID uuid.UUID) (string, bool)
	BusinessName(ctx context.Context, businessID uuid.UUID) (string, bool)
}

type pgRepo struct{ q *db.Queries }

// NewRepo builds the export-job repository over the shared pool.
func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{q: db.New(pool)} }

func (r *pgRepo) Create(ctx context.Context, businessID, requestedBy uuid.UUID, producer, kind, params string) (db.ExportJob, error) {
	return r.q.CreateExportJob(ctx, db.CreateExportJobParams{
		BusinessID:  businessID,
		RequestedBy: requestedBy,
		Producer:    producer,
		Kind:        kind,
		Params:      params,
	})
}

func (r *pgRepo) Get(ctx context.Context, id, businessID uuid.UUID) (db.ExportJob, error) {
	return r.q.GetExportJob(ctx, db.GetExportJobParams{ID: id, BusinessID: businessID})
}

func (r *pgRepo) GetForWorker(ctx context.Context, id uuid.UUID) (db.ExportJob, error) {
	return r.q.GetExportJobForWorker(ctx, id)
}

func (r *pgRepo) List(ctx context.Context, businessID uuid.UUID, producer string, limit int32) ([]db.ExportJob, error) {
	return r.q.ListExportJobs(ctx, db.ListExportJobsParams{BusinessID: businessID, Producer: producer, RowLimit: limit})
}

func (r *pgRepo) MarkProcessing(ctx context.Context, id uuid.UUID) error {
	return r.q.MarkExportJobProcessing(ctx, id)
}

func (r *pgRepo) SetStage(ctx context.Context, id uuid.UUID, stage Stage) (bool, error) {
	n, err := r.q.SetExportJobStage(ctx, db.SetExportJobStageParams{ID: id, Stage: string(stage), Progress: int16(stage.Progress())})
	return n > 0, err
}

func (r *pgRepo) Cancel(ctx context.Context, id, businessID uuid.UUID) (db.ExportJob, bool, error) {
	row, err := r.q.CancelExportJob(ctx, db.CancelExportJobParams{ID: id, BusinessID: businessID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ExportJob{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) MarkReady(ctx context.Context, id uuid.UUID, blobRef, downloadURL, contentType, filename string) error {
	return r.q.MarkExportJobReady(ctx, db.MarkExportJobReadyParams{
		ID:          id,
		BlobRef:     &blobRef,
		DownloadUrl: &downloadURL,
		ContentType: &contentType,
		Filename:    &filename,
	})
}

func (r *pgRepo) MarkFailed(ctx context.Context, id uuid.UUID, errorCode string) error {
	return r.q.MarkExportJobFailed(ctx, db.MarkExportJobFailedParams{ID: id, ErrorCode: &errorCode})
}

// RequesterEmail resolves a requester's email for the "ready" notification. (*string because the
// column is nullable — a passcode-only staff user has no email, so the email is skipped.)
func (r *pgRepo) RequesterEmail(ctx context.Context, userID uuid.UUID) (string, bool) {
	email, err := r.q.GetExportRequesterEmail(ctx, userID)
	if err != nil || email == nil || *email == "" {
		return "", false
	}
	return *email, true
}

// BusinessName resolves the business display name for a producer that wants it in the artifact.
func (r *pgRepo) BusinessName(ctx context.Context, businessID uuid.UUID) (string, bool) {
	name, err := r.q.GetExportBusinessName(ctx, businessID)
	if err != nil || name == "" {
		return "", false
	}
	return name, true
}

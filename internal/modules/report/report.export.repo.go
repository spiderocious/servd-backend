package report

import (
	"context"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ExportRepository persists report-export jobs (sprint-013, note-01 #11). Separate from the read-only
// Repository because the export flow writes (create + status transitions), where the report reads do
// not.
type ExportRepository interface {
	Create(ctx context.Context, businessID, requestedBy uuid.UUID, kind, rangeCode string) (db.ReportExportJob, error)
	Get(ctx context.Context, id, businessID uuid.UUID) (db.ReportExportJob, error)
	GetForWorker(ctx context.Context, id uuid.UUID) (db.ReportExportJob, error)
	List(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.ReportExportJob, error)
	MarkProcessing(ctx context.Context, id uuid.UUID) error
	MarkReady(ctx context.Context, id uuid.UUID, blobRef, downloadURL string) error
	MarkFailed(ctx context.Context, id uuid.UUID, errorCode string) error
}

type pgExportRepo struct {
	q *db.Queries
}

// NewExportRepo builds the export-job repository over the shared pool.
func NewExportRepo(pool *pgxpool.Pool) ExportRepository { return &pgExportRepo{q: db.New(pool)} }

func (r *pgExportRepo) Create(ctx context.Context, businessID, requestedBy uuid.UUID, kind, rangeCode string) (db.ReportExportJob, error) {
	return r.q.CreateReportExportJob(ctx, db.CreateReportExportJobParams{
		BusinessID:  businessID,
		RequestedBy: requestedBy,
		ReportKind:  kind,
		RangeCode:   rangeCode,
	})
}

func (r *pgExportRepo) Get(ctx context.Context, id, businessID uuid.UUID) (db.ReportExportJob, error) {
	return r.q.GetReportExportJob(ctx, db.GetReportExportJobParams{ID: id, BusinessID: businessID})
}

func (r *pgExportRepo) GetForWorker(ctx context.Context, id uuid.UUID) (db.ReportExportJob, error) {
	return r.q.GetReportExportJobForWorker(ctx, id)
}

func (r *pgExportRepo) List(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.ReportExportJob, error) {
	return r.q.ListReportExportJobs(ctx, db.ListReportExportJobsParams{BusinessID: businessID, RowLimit: limit})
}

func (r *pgExportRepo) MarkProcessing(ctx context.Context, id uuid.UUID) error {
	return r.q.MarkReportExportProcessing(ctx, id)
}

func (r *pgExportRepo) MarkReady(ctx context.Context, id uuid.UUID, blobRef, downloadURL string) error {
	return r.q.MarkReportExportReady(ctx, db.MarkReportExportReadyParams{
		ID: id, BlobRef: &blobRef, DownloadUrl: &downloadURL,
	})
}

func (r *pgExportRepo) MarkFailed(ctx context.Context, id uuid.UUID, errorCode string) error {
	return r.q.MarkReportExportFailed(ctx, db.MarkReportExportFailedParams{ID: id, ErrorCode: &errorCode})
}

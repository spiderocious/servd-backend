// Package exportjob is the generic async export engine: "generate a file off the request path, store
// it, hand back a link, email it". It owns the whole lifecycle once — the export_jobs table, the
// status machine (queued → processing → ready | failed), object-store put + presign, the ready email,
// and the SV-EXP-… code set — so no feature re-implements any of it.
//
// A feature becomes a *producer* by implementing Renderer and registering it under a key:
//
//	engine.Register("report", reportRenderer{...})
//
// RequestExport("report", "summary", paramsJSON) creates a row + enqueues; the worker pops the job,
// looks up the "report" Renderer, calls Render(job) → Artifact{Bytes, ContentType, Filename}, stores
// it, presigns a URL, marks the row ready and emails the requester. kind + params are opaque to the
// engine: each producer defines and parses its own.
package exportjob

import (
	"context"
	"errors"
	"time"

	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// Artifact is a rendered file ready to store and serve.
type Artifact struct {
	Bytes       []byte
	ContentType string // e.g. "application/pdf"
	Filename    string // suggested download name, e.g. "sales-summary-7d.pdf"
}

// Job is the render request handed to a producer's Renderer. BusinessName is resolved by the engine
// (a convenience most producers want in the artifact header); Params is the producer's own JSON.
type Job struct {
	ID           uuid.UUID
	BusinessID   uuid.UUID
	RequestedBy  uuid.UUID
	BusinessName string
	Kind         string // producer sub-type (opaque to the engine)
	Params       string // producer render inputs as JSON (opaque to the engine)

	// Report lets a Renderer announce its progress (StageProcessing once the data is gathered,
	// StageGenerating before it builds the file). It returns ErrCancelled if the owner cancelled the
	// job — the Renderer should then stop and return that error. Always non-nil when run by the engine;
	// a Renderer may ignore it (the engine still reports retrieving → finalizing around Render).
	Report func(ctx context.Context, stage Stage) error
}

// Stage is a coarse step of a job's lifecycle, with a fixed progress percentage (the client renders a
// progress bar + a status line from these).
type Stage string

const (
	StageQueued     Stage = "queued"     // waiting for the worker
	StageRetrieving Stage = "retrieving" // gathering the data
	StageProcessing Stage = "processing" // data retrieved; crunching it
	StageGenerating Stage = "generating" // building the file
	StageFinalizing Stage = "finalizing" // storing it; about to be downloadable ("awaiting download")
	StageReady      Stage = "ready"
)

// Progress is the percentage shown for a stage.
func (s Stage) Progress() int32 {
	switch s {
	case StageRetrieving:
		return 10
	case StageProcessing:
		return 40
	case StageGenerating:
		return 70
	case StageFinalizing:
		return 90
	case StageReady:
		return 100
	}
	return 0
}

// ErrCancelled is returned by Job.Report when the job was cancelled; the worker abandons it quietly.
var ErrCancelled = errors.New("export: cancelled")

// Renderer turns a Job into an Artifact. Implemented by each producer (report, audit, …). A render
// failure returns an error; the engine records it on the row as a failed job.
type Renderer interface {
	// Render produces the artifact. Deterministic from the Job — it must not read request state.
	Render(ctx context.Context, job Job) (Artifact, error)
	// ValidKind reports whether kind is one this producer can render (validated at request time, so a
	// bad kind is a 422 before anything is enqueued).
	ValidKind(kind string) bool
	// Title is the human label for a kind, used in the ready email + the job view.
	Title(kind string) string
}

// EnqueuePayload is the queue message. The worker unmarshals it and drives one job to completion.
type EnqueuePayload struct {
	JobID string `json:"jobId"`
}

// Enqueuer pushes a job onto the work queue. *queue.Queue satisfies it.
type Enqueuer interface {
	Push(ctx context.Context, payload any) error
}

// StorageResolver resolves the active object store at call time (global selection; a runtime admin
// switch is respected). *providers.Registry satisfies it.
type StorageResolver interface {
	Storage(ctx context.Context) (providers.BlobStorage, error)
}

// MailResolver resolves the active email provider at call time. *providers.Registry satisfies it.
type MailResolver interface {
	Email(ctx context.Context) (providers.Emailer, error)
}

// Status values (mirror the export_jobs.status check).
const (
	StatusQueued     = "queued"
	StatusProcessing = "processing"
	StatusReady      = "ready"
	StatusFailed     = "failed"
	StatusCancelled  = "cancelled"
)

// DownloadTTL is how long a presigned export link stays valid.
const DownloadTTL = 7 * 24 * time.Hour

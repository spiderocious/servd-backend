// Package outbox is the transactional outbox (RFC §4h.i): a state change and its side effect stay
// consistent because the event row is written in the SAME Postgres tx as the change. The worker
// drains unpublished rows and hands them to a dispatcher (SSE fan-out, webhooks, email, …).
// Delivery is at-least-once, so events carry an id (event_id) and consumers dedupe.
package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/logging"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Event is a published domain event drained from the outbox.
type Event struct {
	ID         int64
	EventID    uuid.UUID
	Kind       string
	BusinessID *uuid.UUID
	BranchID   *uuid.UUID
	Payload    json.RawMessage
	TraceID    string
	CreatedAt  time.Time
}

// Enqueue writes an outbox row. Call it with a `db.DBTX` that is the SAME transaction as the
// state change (pass tx), so the event is only durable if the change commits (RFC §4h.i).
func Enqueue(ctx context.Context, q db.DBTX, kind string, businessID, branchID *uuid.UUID, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("outbox: marshal payload: %w", err)
	}
	_, err = db.New(q).EnqueueOutbox(ctx, db.EnqueueOutboxParams{
		Kind:       kind,
		BusinessID: pgUUID(businessID),
		BranchID:   pgUUID(branchID),
		Payload:    string(raw),
		TraceID:    logging.TraceFrom(ctx),
	})
	if err != nil {
		return fmt.Errorf("outbox: enqueue: %w", err)
	}
	return nil
}

// Dispatcher delivers a drained event to its side effects. It MUST be idempotent (at-least-once).
type Dispatcher interface {
	Dispatch(ctx context.Context, e Event) error
}

// Worker drains the outbox on an interval and dispatches each event. One per `cmd/worker` process.
type Worker struct {
	pool       *pgxpool.Pool
	q          *db.Queries
	dispatcher Dispatcher
	log        *slog.Logger
	batch      int32
	interval   time.Duration
}

// NewWorker builds the drainer.
func NewWorker(p *pgxpool.Pool, d Dispatcher, log *slog.Logger) *Worker {
	return &Worker{
		pool:       p,
		q:          db.New(p),
		dispatcher: d,
		log:        log,
		batch:      50,
		interval:   1 * time.Second,
	}
}

// Run loops until ctx is cancelled, draining + dispatching. On a dispatch error the event stays
// unpublished (attempts bumped) and is retried next tick — at-least-once.
func (w *Worker) Run(ctx context.Context) {
	t := time.NewTicker(w.interval)
	defer t.Stop()
	w.log.Info("outbox worker started", "interval", w.interval.String(), "batch", w.batch)
	for {
		select {
		case <-ctx.Done():
			w.log.Info("outbox worker stopping")
			return
		case <-t.C:
			w.drainOnce(ctx)
		}
	}
}

func (w *Worker) drainOnce(ctx context.Context) {
	rows, err := w.q.FetchPendingOutbox(ctx, w.batch)
	if err != nil {
		w.log.Error("outbox fetch failed", "err", err.Error())
		return
	}
	for _, r := range rows {
		e := toEvent(r)
		ectx := logging.WithTrace(ctx, e.TraceID)
		if err := w.dispatcher.Dispatch(ectx, e); err != nil {
			w.log.Error("outbox dispatch failed", "event", e.Kind, "id", e.ID, "err", err.Error())
			_ = w.q.MarkOutboxFailed(ctx, db.MarkOutboxFailedParams{ID: e.ID, LastError: strptr(err.Error())})
			continue
		}
		if err := w.q.MarkOutboxPublished(ctx, e.ID); err != nil {
			w.log.Error("outbox mark published failed", "id", e.ID, "err", err.Error())
		}
	}
}

// PendingCount reports how many events are waiting (feeds the outbox-lag metric).
func (w *Worker) PendingCount(ctx context.Context) (int64, error) {
	var n int64
	err := w.pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE published_at IS NULL`).Scan(&n)
	return n, err
}

func toEvent(r db.OutboxEvent) Event {
	return Event{
		ID:         r.ID,
		EventID:    r.EventID,
		Kind:       r.Kind,
		BusinessID: fromPgUUID(r.BusinessID),
		BranchID:   fromPgUUID(r.BranchID),
		Payload:    json.RawMessage(r.Payload),
		TraceID:    r.TraceID,
		CreatedAt:  r.CreatedAt,
	}
}

func pgUUID(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{Valid: false}
	}
	return pgtype.UUID{Bytes: *id, Valid: true}
}

func fromPgUUID(p pgtype.UUID) *uuid.UUID {
	if !p.Valid {
		return nil
	}
	id := uuid.UUID(p.Bytes)
	return &id
}

func strptr(s string) *string { return &s }

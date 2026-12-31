package businesscopy

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/google/uuid"

	"servd/backend/internal/platform/outbox"
)

// EventKind is the outbox kind the identity module enqueues for add-a-branch (D6). Mirrors
// identity.EventBusinessCopyRequested; duplicated here to avoid importing the identity module into the
// worker's copy dispatcher.
const EventKind = "identity.business.copy_requested"

// payload is the copy_requested event body.
type payload struct {
	TargetBusinessID string `json:"targetBusinessId"`
	SourceBusinessID string `json:"sourceBusinessId"`
	CopyMenu         bool   `json:"copyMenu"`
	CopyTables       bool   `json:"copyTables"`
}

// Dispatcher consumes identity.business.copy_requested and deep-copies the menu/tables; every other kind
// is forwarded to next. Idempotent (the Copier skips a half that's already populated), so at-least-once
// delivery is safe.
type Dispatcher struct {
	copier *Copier
	next   outbox.Dispatcher
	log    *slog.Logger
}

func NewDispatcher(copier *Copier, next outbox.Dispatcher, log *slog.Logger) *Dispatcher {
	return &Dispatcher{copier: copier, next: next, log: log}
}

func (d *Dispatcher) Dispatch(ctx context.Context, e outbox.Event) error {
	if e.Kind != EventKind {
		return d.next.Dispatch(ctx, e)
	}
	var p payload
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		// A malformed payload will never become valid on retry — log + drop (return nil) rather than
		// wedge the outbox on a poison row.
		d.log.Error("business copy: bad payload", "err", err.Error())
		return nil
	}
	src, serr := uuid.Parse(p.SourceBusinessID)
	tgt, terr := uuid.Parse(p.TargetBusinessID)
	if serr != nil || terr != nil {
		d.log.Error("business copy: bad business ids", "source", p.SourceBusinessID, "target", p.TargetBusinessID)
		return nil
	}
	if err := d.copier.Copy(ctx, Request{
		SourceBusinessID: src, TargetBusinessID: tgt, CopyMenu: p.CopyMenu, CopyTables: p.CopyTables,
	}); err != nil {
		// A real error (DB blip) IS retried — return it so the worker re-drains this row next tick.
		d.log.Error("business copy failed", "target", tgt.String(), "source", src.String(), "err", err.Error())
		return err
	}
	d.log.Info("business copy done", "target", tgt.String(), "source", src.String(), "menu", p.CopyMenu, "tables", p.CopyTables)
	return nil
}

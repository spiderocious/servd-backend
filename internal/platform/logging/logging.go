// Package logging provides structured JSON logs (RFC §4d): one event per line, carrying the
// request's trace_id so "grab a response code → trace it" works. Built on stdlib slog — no
// extra dependency. No PII in logs (callers must mask; we never log raw bodies by default).
package logging

import (
	"context"
	"log/slog"
	"os"
)

type ctxKey int

const traceKey ctxKey = iota

// New builds the base logger. In production it emits JSON; in development a more readable
// text handler, both at the given level.
func New(env string) *slog.Logger {
	level := slog.LevelInfo
	if env != "production" {
		level = slog.LevelDebug
	}
	var h slog.Handler
	if env == "production" {
		h = slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})
	} else {
		h = slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level})
	}
	return slog.New(h)
}

// WithTrace stores the trace id in context.
func WithTrace(ctx context.Context, traceID string) context.Context {
	return context.WithValue(ctx, traceKey, traceID)
}

// TraceFrom reads the trace id from context ("" if none).
func TraceFrom(ctx context.Context) string {
	if v, ok := ctx.Value(traceKey).(string); ok {
		return v
	}
	return ""
}

// FromContext returns a logger that automatically includes the context's trace_id.
func FromContext(ctx context.Context, base *slog.Logger) *slog.Logger {
	if tid := TraceFrom(ctx); tid != "" {
		return base.With("trace_id", tid)
	}
	return base
}

package lead

import (
	"context"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/mail"
)

// BookingNotifier is the mail seam the lead module depends on (RFC §2b.iv: depend on an
// interface, not a provider). The platform's notify.Notifier satisfies it. It is optional —
// when nil, the module simply does not send, which must never change the booking outcome.
type BookingNotifier interface {
	SendBookingEmails(ctx context.Context, b mail.Booking) error
}

// Service is the interface other modules depend on (RFC §2b.iv, §9c): callers hold THIS, never
// the concrete service or the repo.
type Service interface {
	Create(ctx context.Context, in CreateDemoRequestInput) httpx.ServiceResult[DemoRequestView]
}

// Repository is the data-access seam (Mongo only — no business logic, RFC §2d.ii).
type Repository interface {
	// FindByRequestID returns a stored request for idempotent retries (spec §Duplicates).
	// Returns (nil, nil) when absent.
	FindByRequestID(ctx context.Context, requestID string) (*demoDoc, error)
	// Insert stores a new booking. Returns ErrRequestExists on a requestId collision or
	// ErrSlotTaken on a meeting-slot collision (spec §Double bookings).
	Insert(ctx context.Context, doc demoDoc) error
	// EnsureIndexes creates the module's indexes idempotently (additive, non-destructive).
	EnsureIndexes(ctx context.Context) error
}

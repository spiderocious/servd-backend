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
	// Availability lists the still-bookable hourly slots for a date (dynamic, so the popup shows
	// only unbooked times). Best-effort: the 409 on Create remains the authority.
	Availability(ctx context.Context, date string) httpx.ServiceResult[AvailabilityView]
}

// Repository is the data-access seam (Mongo only — no business logic, RFC §2d.ii).
type Repository interface {
	// FindByRequestID returns a stored request for idempotent retries (spec §Duplicates).
	// Returns (nil, nil) when absent.
	FindByRequestID(ctx context.Context, requestID string) (*demoDoc, error)
	// Insert stores a new booking. Returns ErrRequestExists on a requestId collision or
	// ErrSlotTaken on a meeting-slot collision (spec §Double bookings).
	Insert(ctx context.Context, doc demoDoc) error
	// BookedTimesForDate returns the set of booked meeting times ("HH:MM") for a given date
	// (YYYY-MM-DD), used by the availability endpoint. The set is keyed by time; an empty map
	// means nothing is booked that day.
	BookedTimesForDate(ctx context.Context, date string) (map[string]bool, error)
	// EnsureIndexes creates the module's indexes idempotently (additive, non-destructive), and
	// rebuilds the slot index when its spec changed (v1 mode+slot → v2 slot-only).
	EnsureIndexes(ctx context.Context) error
}

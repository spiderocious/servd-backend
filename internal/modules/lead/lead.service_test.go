package lead

import (
	"context"
	"errors"
	"testing"
	"time"

	"servd/backend/internal/platform/mail"
)

// --- fakes ---

type fakeRepo struct {
	byReqID   map[string]*demoDoc
	inserted  []demoDoc
	insertErr error
}

func newFakeRepo() *fakeRepo { return &fakeRepo{byReqID: map[string]*demoDoc{}} }

func (r *fakeRepo) FindByRequestID(_ context.Context, id string) (*demoDoc, error) {
	return r.byReqID[id], nil
}
func (r *fakeRepo) Insert(_ context.Context, doc demoDoc) error {
	if r.insertErr != nil {
		return r.insertErr
	}
	r.inserted = append(r.inserted, doc)
	r.byReqID[doc.RequestID] = &doc
	return nil
}
func (r *fakeRepo) EnsureIndexes(_ context.Context) error { return nil }

type fakeNotifier struct {
	calls []mail.Booking
	err   error
}

func (n *fakeNotifier) SendBookingEmails(_ context.Context, b mail.Booking) error {
	n.calls = append(n.calls, b)
	return n.err
}

// fixedNow pins "today" so the date-window validation is deterministic.
func fixedNow() time.Time { return time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC) }

// validInput returns a booking input that passes validation for a Saturday ~5 days ahead.
func validInput(reqID string) CreateDemoRequestInput {
	phone := "0803 000 0000"
	tables := "11-25"
	plan := "pro"
	return CreateDemoRequestInput{
		RequestID: reqID,
		Source:    "landing-page",
		Contact:   Contact{Name: "Adaeze Okafor", Email: "adaeze@example.com", Phone: &phone},
		Restaurant: Restaurant{
			Name: "Peppersoup Villa", Type: "cafe", Tables: &tables, Locations: "1",
		},
		Plan: &plan,
		Meeting: Meeting{
			Mode: "video_call", Date: "2026-12-19", Time: "10:00", Timezone: "Africa/Lagos",
			StartsAt: "2026-12-19T10:00:00+01:00",
		},
	}
}

func newSvc(repo Repository, n BookingNotifier) Service {
	return NewService(repo,
		withNow(fixedNow),
		withDispatch(func(fn func()) { fn() }), // synchronous: emails sent before Create returns
		WithNotifier(n),
	)
}

// --- tests ---

func TestSendsOnNewBooking(t *testing.T) {
	repo := newFakeRepo()
	n := &fakeNotifier{}
	res := newSvc(repo, n).Create(context.Background(), validInput("req-new"))

	if !res.IsOk() || res.SuccessCode().Identity != CodeBooked.Identity {
		t.Fatalf("expected CodeBooked, got ok=%v code=%v", res.IsOk(), res.SuccessCode().Identity)
	}
	if len(n.calls) != 1 {
		t.Fatalf("expected one email send, got %d", len(n.calls))
	}
	got := n.calls[0]
	if got.Email != "adaeze@example.com" || got.Restaurant != "Peppersoup Villa" || got.Mode != "video_call" {
		t.Errorf("booking passed to notifier is wrong: %+v", got)
	}
	if got.StartsAt.IsZero() {
		t.Error("StartsAt was not parsed into the booking")
	}
}

func TestDoesNotSendOnDuplicate(t *testing.T) {
	repo := newFakeRepo()
	n := &fakeNotifier{}
	svc := newSvc(repo, n)

	// First call books and sends.
	svc.Create(context.Background(), validInput("req-dupe"))
	// Second call with the same requestId is an idempotent retry — must NOT send again.
	res := svc.Create(context.Background(), validInput("req-dupe"))

	if res.SuccessCode().Identity != CodeDuplicate.Identity {
		t.Fatalf("expected CodeDuplicate on retry, got %v", res.SuccessCode().Identity)
	}
	if len(n.calls) != 1 {
		t.Errorf("duplicate must not trigger another email: got %d sends", len(n.calls))
	}
}

func TestBookingSucceedsWhenEmailFails(t *testing.T) {
	repo := newFakeRepo()
	n := &fakeNotifier{err: errors.New("resend down")}
	res := newSvc(repo, n).Create(context.Background(), validInput("req-mailfail"))

	if !res.IsOk() || res.SuccessCode().Identity != CodeBooked.Identity {
		t.Fatalf("a failed email must NOT fail the booking; got ok=%v code=%v", res.IsOk(), res.SuccessCode().Identity)
	}
	if len(repo.inserted) != 1 {
		t.Errorf("booking should still be persisted: inserted=%d", len(repo.inserted))
	}
}

func TestNoNotifierIsFine(t *testing.T) {
	repo := newFakeRepo()
	// No notifier wired at all — booking must still succeed, nothing sent.
	svc := NewService(repo, withNow(fixedNow), withDispatch(func(fn func()) { fn() }))
	res := svc.Create(context.Background(), validInput("req-nonotify"))
	if !res.IsOk() || res.SuccessCode().Identity != CodeBooked.Identity {
		t.Fatalf("booking must succeed without a notifier; got ok=%v code=%v", res.IsOk(), res.SuccessCode().Identity)
	}
}

package lead

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"servd/backend/internal/platform/httpx"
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
	// Enforce slot uniqueness like the real unique index (keyed on slot_key = startsAt in v2).
	for _, d := range r.inserted {
		if d.SlotKey == doc.SlotKey {
			return ErrSlotTaken
		}
	}
	r.inserted = append(r.inserted, doc)
	r.byReqID[doc.RequestID] = &doc
	return nil
}
func (r *fakeRepo) BookedTimesForDate(_ context.Context, date string) (map[string]bool, error) {
	taken := map[string]bool{}
	for _, d := range r.inserted {
		if d.Meeting.Date == date && d.Meeting.Time != "" {
			taken[d.Meeting.Time] = true
		}
	}
	return taken, nil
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

// fixedNow pins "today" (Monday 14 Dec 2026) so the date-window validation is deterministic.
func fixedNow() time.Time { return time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC) }

// validInput returns a v2 booking that passes validation for Friday 18 Dec 2026 (a weekday, not a
// blocked holiday, within the 180-day window). video_call mode means no phone is required.
func validInput(reqID string) CreateDemoRequestInput {
	return CreateDemoRequestInput{
		RequestID: reqID,
		Source:    "landing-page",
		Contact:   Contact{Name: "Adaeze Okafor", Email: "adaeze@example.com", Phone: nil},
		Restaurant: Restaurant{
			Type: "restaurant", Tables: 18, Locations: "Lekki, Ikeja",
		},
		Meeting: Meeting{
			Mode: "video_call", Date: "2026-12-18", Time: "10:00", Timezone: "Africa/Lagos",
			StartsAt: "2026-12-18T10:00:00+01:00",
		},
	}
}

// withPhoneMode returns a copy of in switched to a phone-requiring mode with an E.164 number.
func withPhoneMode(in CreateDemoRequestInput, mode, phone string) CreateDemoRequestInput {
	in.Meeting.Mode = mode
	if phone == "" {
		in.Contact.Phone = nil
	} else {
		in.Contact.Phone = &phone
	}
	return in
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
	if got.Email != "adaeze@example.com" || got.Mode != "video_call" || got.Tables != "18" || got.Locations != "Lekki, Ikeja" {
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

// --- v2 validation ---

// fieldsOf returns the validation field map from a failed result, or nil.
func fieldsOf(res httpx.ServiceResult[DemoRequestView]) map[string]string {
	if res.IsOk() {
		return nil
	}
	return res.Failure().Fields
}

func TestPhoneRequiredForPhoneModes(t *testing.T) {
	svc := newSvc(newFakeRepo(), &fakeNotifier{})
	// Distinct slot times so the "valid" bookings don't collide on the one-slot-per-time rule.
	slots := map[string]struct{ time, starts string }{
		"phone_call": {"11:00", "2026-12-18T11:00:00+01:00"},
		"whatsapp":   {"12:00", "2026-12-18T12:00:00+01:00"},
	}
	for _, mode := range []string{"phone_call", "whatsapp"} {
		// Missing phone on a phone mode → rejected.
		res := svc.Create(context.Background(), withPhoneMode(validInput("req-"+mode+"-nophone"), mode, ""))
		if f := fieldsOf(res); f["contact.phone"] != "required" {
			t.Errorf("%s without phone: expected contact.phone=required, got %v", mode, f)
		}
		// Valid E.164 → accepted (on its own slot).
		in := withPhoneMode(validInput("req-"+mode+"-ok"), mode, "+2348030000000")
		in.Meeting.Time = slots[mode].time
		in.Meeting.StartsAt = slots[mode].starts
		ok := svc.Create(context.Background(), in)
		if !ok.IsOk() {
			t.Errorf("%s with valid E.164 phone should book, got %v", mode, fieldsOf(ok))
		}
	}
}

func TestPhoneFormatAndDisallowed(t *testing.T) {
	svc := newSvc(newFakeRepo(), &fakeNotifier{})
	// Non-E.164 (local format with spaces/leading 0) on a phone mode → invalid.
	bad := svc.Create(context.Background(), withPhoneMode(validInput("req-badphone"), "phone_call", "0803 000 0000"))
	if f := fieldsOf(bad); f["contact.phone"] != "invalid" {
		t.Errorf("local-format phone should be invalid, got %v", f)
	}
	// A phone number sent with a non-phone mode (video_call) → not allowed.
	p := "+2348030000000"
	in := validInput("req-phone-on-video")
	in.Contact.Phone = &p // mode stays video_call
	res := svc.Create(context.Background(), in)
	if f := fieldsOf(res); f["contact.phone"] == "" {
		t.Errorf("phone on a non-phone mode should be rejected, got %v", f)
	}
}

func TestTablesAndLocationsBounds(t *testing.T) {
	svc := newSvc(newFakeRepo(), &fakeNotifier{})
	// tables out of range
	for _, n := range []int{0, 10000} {
		in := validInput("req-tables")
		in.Restaurant.Tables = n
		if f := fieldsOf(svc.Create(context.Background(), in)); f["restaurant.tables"] != "invalid" {
			t.Errorf("tables=%d should be invalid, got %v", n, f)
		}
	}
	// locations empty / too long
	in := validInput("req-loc-empty")
	in.Restaurant.Locations = "   "
	if f := fieldsOf(svc.Create(context.Background(), in)); f["restaurant.locations"] != "required" {
		t.Errorf("blank locations should be required, got %v", f)
	}
	in2 := validInput("req-loc-long")
	in2.Restaurant.Locations = strings.Repeat("x", 201)
	if f := fieldsOf(svc.Create(context.Background(), in2)); f["restaurant.locations"] != "too long" {
		t.Errorf("201-char locations should be too long, got %v", f)
	}
}

func TestDateRules(t *testing.T) {
	svc := newSvc(newFakeRepo(), &fakeNotifier{})
	cases := []struct {
		name, date, starts, want string
	}{
		// Sat 19 Dec 2026 is a weekend.
		{"weekend", "2026-12-19", "2026-12-19T10:00:00+01:00", "must be a weekday"},
		// Fri 25 Dec 2026 is a blocked holiday (Christmas) — also lands on a weekday.
		{"holiday-christmas", "2026-12-25", "2026-12-25T10:00:00+01:00", "is a public holiday"},
		// 1 Jan 2027 is a blocked holiday (Friday).
		{"holiday-newyear", "2027-01-01", "2027-01-01T10:00:00+01:00", "is a public holiday"},
		// Beyond 180 days from 14 Dec 2026.
		{"too-far", "2027-07-01", "2027-07-01T10:00:00+01:00", "must be within 180 days"},
	}
	for _, c := range cases {
		in := validInput("req-date-" + c.name)
		in.Meeting.Date = c.date
		in.Meeting.StartsAt = c.starts
		if f := fieldsOf(svc.Create(context.Background(), in)); f["meeting.date"] != c.want {
			t.Errorf("%s: expected meeting.date=%q, got %v", c.name, c.want, f)
		}
	}
}

func TestOneSlotPerTimeRegardlessOfMode(t *testing.T) {
	repo := newFakeRepo()
	svc := newSvc(repo, &fakeNotifier{})
	// Book a video_call at the slot.
	first := svc.Create(context.Background(), validInput("req-slot-1"))
	if !first.IsOk() {
		t.Fatalf("first booking should succeed, got %v", fieldsOf(first))
	}
	// A DIFFERENT mode (whatsapp) at the SAME startsAt must now 409 (v2: one booking per slot).
	second := withPhoneMode(validInput("req-slot-2"), "whatsapp", "+2348030000000")
	// keep the same date/time/startsAt as validInput
	res := svc.Create(context.Background(), second)
	if res.IsOk() || res.Failure().Code.Identity != CodeSlotTaken.Identity {
		t.Fatalf("same slot under a different mode should be CodeSlotTaken, got ok=%v", res.IsOk())
	}
}

// --- availability ---

func TestAvailabilityReturnsOnlyFreeSlots(t *testing.T) {
	repo := newFakeRepo()
	svc := newSvc(repo, &fakeNotifier{})
	// Book 10:00 on the valid date.
	svc.Create(context.Background(), validInput("req-avail-booked"))

	res := svc.Availability(context.Background(), "2026-12-18")
	if !res.IsOk() {
		t.Fatalf("availability should succeed, got failure")
	}
	slots := res.Value().Slots
	for _, s := range slots {
		if s == "10:00" {
			t.Errorf("10:00 is booked and must not appear in free slots: %v", slots)
		}
	}
	if len(slots) != len(meetingTimesOrdered)-1 {
		t.Errorf("expected %d free slots, got %d: %v", len(meetingTimesOrdered)-1, len(slots), slots)
	}
}

func TestAvailabilityEmptyForInvalidDate(t *testing.T) {
	svc := newSvc(newFakeRepo(), &fakeNotifier{})
	// Weekend → no slots, but a successful 200 (the calendar greys the day out itself).
	res := svc.Availability(context.Background(), "2026-12-19")
	if !res.IsOk() {
		t.Fatalf("availability on a weekend should be a 200 with no slots, got failure")
	}
	if len(res.Value().Slots) != 0 {
		t.Errorf("weekend should have zero slots, got %v", res.Value().Slots)
	}
	// Malformed date → validation error.
	bad := svc.Availability(context.Background(), "nope")
	if bad.IsOk() {
		t.Errorf("malformed date should fail validation")
	}
}

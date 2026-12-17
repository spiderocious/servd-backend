package lead

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/logging"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// service is the business logic (RFC §2d.i): typed input in, ServiceResult[T] out. It never
// sees *gin.Context and never panics a domain error. It re-validates EVERY field (the endpoint
// is public), handles idempotent retries by requestId, and rejects double-booked slots.
type service struct {
	repo Repository
	// now is injectable so tests can pin "today" for the date-window rule.
	now func() time.Time
	// notifier sends the booking emails. Optional: nil = don't send (never affects the booking).
	notifier BookingNotifier
	// log is used for the detached email-send path (nil = slog.Default()).
	log *slog.Logger
	// dispatch runs the email send. Default is a detached goroutine so a slow/failed send never
	// blocks or fails the HTTP response (HANDOFF rule 4). Tests override it to run synchronously.
	dispatch func(func())
}

func NewService(repo Repository, opts ...ServiceOption) Service {
	s := &service{
		repo:     repo,
		now:      func() time.Time { return time.Now() },
		log:      slog.Default(),
		dispatch: func(fn func()) { go fn() },
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// ServiceOption configures the service at construction (constructor injection, RFC §9e).
type ServiceOption func(*service)

// WithNotifier wires the mail seam. When unset, the module does not send any email.
func WithNotifier(n BookingNotifier) ServiceOption { return func(s *service) { s.notifier = n } }

// WithLogger sets the logger used by the detached email-send path.
func WithLogger(l *slog.Logger) ServiceOption {
	return func(s *service) {
		if l != nil {
			s.log = l
		}
	}
}

// withNow pins the clock (used by tests for the date-window rule).
func withNow(now func() time.Time) ServiceOption { return func(s *service) { s.now = now } }

// withDispatch overrides how the email send is scheduled (tests run it synchronously).
func withDispatch(d func(func())) ServiceOption { return func(s *service) { s.dispatch = d } }

var (
	emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	dateRe  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	// phoneRe is E.164: "+", a non-zero country code, then digits — no spaces. The site strips
	// the leading 0 and any spaces before sending.
	phoneRe = regexp.MustCompile(`^\+[1-9]\d{7,14}$`)
)

// blockedHolidays are the public holidays the booking calendar blocks, matched by month+day in
// ANY year (the site greys out the same days). Add to this set to block more.
var blockedHolidays = map[string]bool{
	"12-25": true, // Christmas Day
	"12-26": true, // Boxing Day
	"01-01": true, // New Year's Day
}

// bookingWindowDays is how far ahead a demo may be booked (from tomorrow).
const bookingWindowDays = 180

func (s *service) Create(ctx context.Context, in CreateDemoRequestInput) httpx.ServiceResult[DemoRequestView] {
	// ---- validate every field (spec §Validation) ----
	f := map[string]string{}

	in.RequestID = strings.TrimSpace(in.RequestID)
	if in.RequestID == "" {
		f["requestId"] = "required"
	}
	if strings.TrimSpace(in.Source) != sourceValue {
		f["source"] = "must be " + sourceValue
	}

	// contact
	name := strings.TrimSpace(in.Contact.Name)
	if name == "" {
		f["contact.name"] = "required"
	} else if len(name) < 2 {
		f["contact.name"] = "too short"
	} else if len(name) > 100 {
		f["contact.name"] = "too long"
	}
	email := strings.TrimSpace(in.Contact.Email)
	if email == "" {
		f["contact.email"] = "required"
	} else if len(email) > 254 || !emailRe.MatchString(email) {
		f["contact.email"] = "invalid"
	}
	// phone: required (E.164) for phone_call/whatsapp, must be null/empty otherwise.
	phone := ""
	if in.Contact.Phone != nil {
		phone = strings.TrimSpace(*in.Contact.Phone)
	}
	if phoneModes[in.Meeting.Mode] {
		if phone == "" {
			f["contact.phone"] = "required"
		} else if !phoneRe.MatchString(phone) {
			f["contact.phone"] = "invalid"
		}
	} else if phone != "" {
		// A non-phone mode must not carry a phone number (the popup clears it).
		f["contact.phone"] = "not allowed for this meeting type"
	}

	// restaurant
	if !restaurantTypes[in.Restaurant.Type] {
		f["restaurant.type"] = "invalid"
	}
	if in.Restaurant.Tables < 1 || in.Restaurant.Tables > 9999 {
		f["restaurant.tables"] = "invalid"
	}
	locations := strings.TrimSpace(in.Restaurant.Locations)
	if locations == "" {
		f["restaurant.locations"] = "required"
	} else if len(locations) > 200 {
		f["restaurant.locations"] = "too long"
	}

	// meeting
	if !meetingModes[in.Meeting.Mode] {
		f["meeting.mode"] = "invalid"
	}
	if !meetingTimes[in.Meeting.Time] {
		f["meeting.time"] = "invalid"
	}
	if in.Meeting.Timezone != meetingTZ {
		f["meeting.timezone"] = "must be " + meetingTZ
	}
	if !dateRe.MatchString(in.Meeting.Date) {
		f["meeting.date"] = "invalid"
	} else if msg := s.validateDate(in.Meeting.Date); msg != "" {
		f["meeting.date"] = msg
	}
	if !validStartsAt(in.Meeting) {
		f["meeting.startsAt"] = "must match date, time and the +01:00 offset"
	}

	if len(f) > 0 {
		return httpx.Err[DemoRequestView](httpx.NewFailure(CodeValidation).WithFields(f))
	}

	// ---- idempotent retry: same requestId already booked → 2xx, don't book again (spec §Duplicates) ----
	if existing, err := s.repo.FindByRequestID(ctx, in.RequestID); err != nil {
		return httpx.Err[DemoRequestView](httpx.NewFailure(CodePersist).WithDiagnostic(err.Error()))
	} else if existing != nil {
		return httpx.Ok(existing.toView(), CodeDuplicate)
	}

	// ---- build + persist ----
	doc := demoDoc{
		ID:        primitive.NewObjectID().Hex(),
		RequestID: in.RequestID,
		Source:    sourceValue,
		Contact:   contactDoc{Name: name, Email: email, Phone: trimPtr(in.Contact.Phone)},
		Restaurant: restaurantDoc{
			Type: in.Restaurant.Type, Tables: in.Restaurant.Tables, Locations: locations,
		},
		Meeting:   meetingDoc{Mode: in.Meeting.Mode, Date: in.Meeting.Date, Time: in.Meeting.Time, Timezone: in.Meeting.Timezone, StartsAt: in.Meeting.StartsAt},
		SlotKey:   in.Meeting.StartsAt, // one booking per time slot, regardless of meeting mode (v2)
		Status:    "booked",
		TraceID:   logging.TraceFrom(ctx),
		CreatedAt: s.now().UTC(),
	}

	switch err := s.repo.Insert(ctx, doc); {
	case err == nil:
		// New booking only (never on CodeDuplicate): send the confirmation + team emails.
		// Saved first, so a failed email can never fail the booking (HANDOFF rule 4). Fire on a
		// detached goroutine with a fresh context — the request ctx is cancelled once we respond.
		s.notifyBooked(doc)
		return httpx.Ok(doc.toView(), CodeBooked)
	case errors.Is(err, ErrSlotTaken):
		return httpx.Err[DemoRequestView](httpx.NewFailure(CodeSlotTaken))
	case errors.Is(err, ErrRequestExists):
		// Lost a race with a concurrent identical retry — treat as the idempotent success.
		if existing, ferr := s.repo.FindByRequestID(ctx, in.RequestID); ferr == nil && existing != nil {
			return httpx.Ok(existing.toView(), CodeDuplicate)
		}
		return httpx.Ok(doc.toView(), CodeDuplicate)
	default:
		return httpx.Err[DemoRequestView](httpx.NewFailure(CodePersist).WithDiagnostic(err.Error()))
	}
}

// Availability returns the still-bookable hourly slots for a date (GET
// /demo-requests/availability). It applies the SAME date rules as Create (weekday, window,
// holidays) — an invalid date yields an empty slot list so the calendar shows no times. For a
// valid date it reads the booked start-times from the repo and subtracts them from the full slot
// set. Best-effort only: the unique slot index + 409 on submit remain the authority, so a slot
// listed here may be taken by the time the visitor books (the popup handles the 409).
func (s *service) Availability(ctx context.Context, date string) httpx.ServiceResult[AvailabilityView] {
	date = strings.TrimSpace(date)
	if !dateRe.MatchString(date) {
		return httpx.Err[AvailabilityView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"date": "invalid"}))
	}
	// An out-of-window / weekend / holiday date is not an error for this endpoint — it simply has
	// no bookable slots. The calendar greys the day out on its own rules; this keeps the two in step.
	if msg := s.validateDate(date); msg != "" {
		return httpx.Ok(AvailabilityView{Date: date, Slots: []string{}}, CodeAvailability)
	}

	taken, err := s.repo.BookedTimesForDate(ctx, date)
	if err != nil {
		return httpx.Err[AvailabilityView](httpx.NewFailure(CodePersist).WithDiagnostic(err.Error()))
	}
	free := make([]string, 0, len(meetingTimesOrdered))
	for _, t := range meetingTimesOrdered {
		if !taken[t] {
			free = append(free, t)
		}
	}
	return httpx.Ok(AvailabilityView{Date: date, Slots: free}, CodeAvailability)
}

// notifyBooked sends the booking emails off the request path. It uses a fresh, bounded context
// (the HTTP request's context is cancelled the moment we return the 201), preserves the trace_id
// for log correlation, and recovers from any panic so a mail bug can never crash the process.
func (s *service) notifyBooked(doc demoDoc) {
	if s.notifier == nil {
		return
	}
	booking := doc.toBooking()
	traceID := doc.TraceID
	s.dispatch(func() {
		defer func() {
			if r := recover(); r != nil {
				s.log.Error("panic while sending booking emails", "booking", booking.ID, "panic", r)
			}
		}()
		ctx, cancel := context.WithTimeout(logging.WithTrace(context.Background(), traceID), 30*time.Second)
		defer cancel()
		if err := s.notifier.SendBookingEmails(ctx, booking); err != nil {
			s.log.Error("booking emails failed (booking is unaffected)", "booking", booking.ID, "trace_id", traceID, "err", err)
		}
	})
}

// lagosLoc returns the Africa/Lagos location, falling back to a fixed +01:00 zone if tzdata is
// unavailable in the container (Lagos is UTC+1 all year, so the fallback is exact).
func lagosLoc() *time.Location {
	if loc, err := time.LoadLocation(meetingTZ); err == nil {
		return loc
	}
	return time.FixedZone("WAT", 1*60*60)
}

// validateDate enforces the v2 date rules: Lagos time, tomorrow..180 days ahead, weekdays only
// (no Saturday or Sunday), and not a blocked public holiday. Returns "" when the date is bookable,
// otherwise a short reason used as the field error. Shared with the availability endpoint so the
// two can never drift.
func (s *service) validateDate(date string) string {
	loc := lagosLoc()
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return "invalid"
	}
	todayLagos := s.now().In(loc)
	today := time.Date(todayLagos.Year(), todayLagos.Month(), todayLagos.Day(), 0, 0, 0, 0, loc)
	if !d.After(today) {
		return "must be tomorrow or later"
	}
	if d.After(today.AddDate(0, 0, bookingWindowDays)) {
		return "must be within 180 days"
	}
	if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return "must be a weekday"
	}
	if blockedHolidays[d.Format("01-02")] {
		return "is a public holiday"
	}
	return ""
}

// validStartsAt checks startsAt is ISO-8601 and agrees with date+time at the +01:00 offset.
func validStartsAt(m Meeting) bool {
	t, err := time.Parse(time.RFC3339, m.StartsAt)
	if err != nil {
		return false
	}
	_, offset := t.Zone()
	if offset != 1*60*60 { // +01:00
		return false
	}
	return t.Format("2006-01-02") == m.Date && t.Format("15:04") == m.Time
}

func trimPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	if v == "" {
		return nil
	}
	return &v
}

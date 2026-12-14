package lead

import (
	"context"
	"errors"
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
}

func NewService(repo Repository) Service {
	return &service{repo: repo, now: func() time.Time { return time.Now() }}
}

var (
	emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	dateRe  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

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
	} else if len(name) > 100 {
		f["contact.name"] = "too long"
	}
	email := strings.TrimSpace(in.Contact.Email)
	if email == "" {
		f["contact.email"] = "required"
	} else if len(email) > 254 || !emailRe.MatchString(email) {
		f["contact.email"] = "invalid"
	}
	if in.Contact.Phone != nil && len(strings.TrimSpace(*in.Contact.Phone)) > 30 {
		f["contact.phone"] = "too long"
	}

	// restaurant
	rname := strings.TrimSpace(in.Restaurant.Name)
	if rname == "" {
		f["restaurant.name"] = "required"
	} else if len(rname) > 120 {
		f["restaurant.name"] = "too long"
	}
	if !restaurantTypes[in.Restaurant.Type] {
		f["restaurant.type"] = "invalid"
	}
	if in.Restaurant.Tables != nil && !tablesBuckets[*in.Restaurant.Tables] {
		f["restaurant.tables"] = "invalid"
	}
	if !locationBuckets[in.Restaurant.Locations] {
		f["restaurant.locations"] = "invalid"
	}

	// plan (nullable)
	if in.Plan != nil && !planValues[*in.Plan] {
		f["plan"] = "invalid"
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
			Name: rname, Type: in.Restaurant.Type, Tables: in.Restaurant.Tables, Locations: in.Restaurant.Locations,
		},
		Plan:      in.Plan,
		Meeting:   meetingDoc{Mode: in.Meeting.Mode, Date: in.Meeting.Date, Time: in.Meeting.Time, Timezone: in.Meeting.Timezone, StartsAt: in.Meeting.StartsAt},
		SlotKey:   in.Meeting.Mode + "|" + in.Meeting.StartsAt, // one booking per mode+slot
		Status:    "booked",
		TraceID:   logging.TraceFrom(ctx),
		CreatedAt: s.now().UTC(),
	}

	switch err := s.repo.Insert(ctx, doc); {
	case err == nil:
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

// validateDate enforces: Lagos time, tomorrow..60 days ahead, never a Sunday (spec).
func (s *service) validateDate(date string) string {
	loc, err := time.LoadLocation(meetingTZ)
	if err != nil {
		loc = time.FixedZone("WAT", 1*60*60) // +01:00 fallback if tzdata is unavailable
	}
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return "invalid"
	}
	todayLagos := s.now().In(loc)
	today := time.Date(todayLagos.Year(), todayLagos.Month(), todayLagos.Day(), 0, 0, 0, 0, loc)
	if !d.After(today) {
		return "must be tomorrow or later"
	}
	if d.After(today.AddDate(0, 0, 60)) {
		return "must be within 60 days"
	}
	if d.Weekday() == time.Sunday {
		return "cannot be a Sunday"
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

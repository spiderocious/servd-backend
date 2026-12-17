package lead

import (
	"strconv"
	"time"

	"servd/backend/internal/platform/mail"
)

// Wire + row types for the demo-request module (RFC §2d-bis). This matches the landing-page v2
// contract (landing-page/docs/demo-request-v2-handoff.md): one POST from the redesigned "Book a
// free Servd demo" popup, nested contact/restaurant/meeting, enums, and a requestId for dedupe.
//
// v2 changes from v1 (same route, breaking): restaurant.name and plan removed; restaurant.type
// adds "restaurant"; tables is a whole number (not a bucket); locations is free text (not a
// bucket); phone is E.164 and required for phone_call/whatsapp; meeting modes become
// phone_call/whatsapp/video_call/email; dates are weekdays only up to 180 days with 3 holidays
// blocked; times are hourly 09:00–16:00; a slot is one booking regardless of meeting mode.

// --- enums (validated server-side; "anyone can call this endpoint directly") ---

var (
	restaurantTypes = set("restaurant", "fine_dining", "bar_or_lounge", "hotel", "cafe", "food_court", "other")
	meetingModes    = set("phone_call", "whatsapp", "video_call", "email")
	meetingTimes    = set("09:00", "10:00", "11:00", "12:00", "13:00", "14:00", "15:00", "16:00")
	// meetingTimesOrdered is the slot list in display order, used by the availability endpoint.
	meetingTimesOrdered = []string{"09:00", "10:00", "11:00", "12:00", "13:00", "14:00", "15:00", "16:00"}
	// phoneModes are the meeting modes that REQUIRE a phone number (E.164).
	phoneModes  = set("phone_call", "whatsapp")
	meetingTZ   = "Africa/Lagos"
	sourceValue = "landing-page"
)

// CreateDemoRequestInput is the parsed request body (wire IN). contact.phone is a pointer so we
// can tell "absent/null" from "empty string" — the spec sends null when no phone is required.
type CreateDemoRequestInput struct {
	RequestID  string     `json:"requestId"`
	Source     string     `json:"source"`
	Contact    Contact    `json:"contact"`
	Restaurant Restaurant `json:"restaurant"`
	Meeting    Meeting    `json:"meeting"`
}

type Contact struct {
	Name  string  `json:"name"`
	Email string  `json:"email"`
	Phone *string `json:"phone"` // nullable: null unless mode is phone_call/whatsapp
}

type Restaurant struct {
	Type      string `json:"type"`
	Tables    int    `json:"tables"`    // whole number, 1..9999
	Locations string `json:"locations"` // free text naming the areas, 1..200 chars
}

type Meeting struct {
	Mode     string `json:"mode"`
	Date     string `json:"date"`     // YYYY-MM-DD
	Time     string `json:"time"`     // HH:MM from the allowed slots
	Timezone string `json:"timezone"` // always Africa/Lagos
	StartsAt string `json:"startsAt"` // ISO-8601 with +01:00
}

// DemoRequestView is the wire OUT type (the popup only reads the status, but we return a tidy
// summary so the response is useful to anyone calling it directly).
type DemoRequestView struct {
	ID         string     `json:"id"`
	RequestID  string     `json:"requestId"`
	Contact    Contact    `json:"contact"`
	Restaurant Restaurant `json:"restaurant"`
	Meeting    Meeting    `json:"meeting"`
	Status     string     `json:"status"` // "booked"
	CreatedAt  time.Time  `json:"createdAt"`
}

// AvailabilityView is returned by GET /demo-requests/availability?date=YYYY-MM-DD. It lists only
// the still-bookable hourly slots for that date, in display order. An invalid date (weekend,
// blocked holiday, or outside the booking window) returns an empty slots list — the calendar
// then shows no times for that day. This is a best-effort hint: the unique slot index and the
// 409 on submit remain the authority, so a slot shown here can still be taken by the time the
// visitor books.
type AvailabilityView struct {
	Date  string   `json:"date"`  // echoes the requested date (YYYY-MM-DD)
	Slots []string `json:"slots"` // free times, e.g. ["09:00","11:00","14:00"]; [] if none/invalid
}

// demoDoc is the Mongo document (row type). slotKey is the uniqueness key for double-booking
// detection; requestId is the idempotency key for retries.
//
// NOTE on mixed shapes: v1 rows (pre-cutover) stored restaurant.name, plan, a bucketed tables
// string and a `mode|startsAt` slot_key. v2 rows drop name/plan, store tables as an int, and key
// the slot on startsAt alone. We keep both shapes (no migration): v2 fields that v1 lacks decode
// to their zero value, which the mappers tolerate. See demo-request-v2-handoff.md §Stored data.
type demoDoc struct {
	ID         string        `bson:"_id"`
	RequestID  string        `bson:"request_id"`
	Source     string        `bson:"source"`
	Contact    contactDoc    `bson:"contact"`
	Restaurant restaurantDoc `bson:"restaurant"`
	Meeting    meetingDoc    `bson:"meeting"`
	SlotKey    string        `bson:"slot_key"` // v2: startsAt — one booking per slot, any mode
	Status     string        `bson:"status"`
	TraceID    string        `bson:"trace_id"`
	CreatedAt  time.Time     `bson:"created_at"`
}

type contactDoc struct {
	Name  string  `bson:"name"`
	Email string  `bson:"email"`
	Phone *string `bson:"phone,omitempty"`
}
type restaurantDoc struct {
	Type      string `bson:"type"`
	Tables    int    `bson:"tables"`
	Locations string `bson:"locations"`
}
type meetingDoc struct {
	Mode     string `bson:"mode"`
	Date     string `bson:"date"`
	Time     string `bson:"time"`
	Timezone string `bson:"timezone"`
	StartsAt string `bson:"starts_at"`
}

func (d demoDoc) toView() DemoRequestView {
	return DemoRequestView{
		ID:         d.ID,
		RequestID:  d.RequestID,
		Contact:    Contact{Name: d.Contact.Name, Email: d.Contact.Email, Phone: d.Contact.Phone},
		Restaurant: Restaurant{Type: d.Restaurant.Type, Tables: d.Restaurant.Tables, Locations: d.Restaurant.Locations},
		Meeting:    Meeting{Mode: d.Meeting.Mode, Date: d.Meeting.Date, Time: d.Meeting.Time, Timezone: d.Meeting.Timezone, StartsAt: d.Meeting.StartsAt},
		Status:     d.Status,
		CreatedAt:  d.CreatedAt,
	}
}

// toBooking maps a stored demo request to the mail package's Booking: parse starts_at into a
// time.Time, and use "" for a skipped phone. v2 drops restaurant name and plan; tables is a
// number rendered as text for the email, locations is free text.
func (d demoDoc) toBooking() mail.Booking {
	startsAt, err := time.Parse(time.RFC3339, d.Meeting.StartsAt)
	if err != nil {
		// Validation already guaranteed a well-formed +01:00 timestamp before persistence; if a
		// legacy row is somehow malformed, fall back to the creation time so the email still renders.
		startsAt = d.CreatedAt
	}
	tables := ""
	if d.Restaurant.Tables > 0 {
		tables = strconv.Itoa(d.Restaurant.Tables)
	}
	return mail.Booking{
		ID:        d.ID,
		RequestID: d.RequestID,
		Source:    d.Source,
		Name:      d.Contact.Name,
		Email:     d.Contact.Email,
		Phone:     deref(d.Contact.Phone),
		Type:      d.Restaurant.Type,
		Tables:    tables,
		Locations: d.Restaurant.Locations,
		Mode:      d.Meeting.Mode,
		StartsAt:  startsAt,
		CreatedAt: d.CreatedAt,
	}
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func set(vals ...string) map[string]bool {
	m := make(map[string]bool, len(vals))
	for _, v := range vals {
		m[v] = true
	}
	return m
}

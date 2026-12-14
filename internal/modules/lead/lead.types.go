package lead

import "time"

// Wire + row types for the demo-request module (RFC §2d-bis). This matches the landing-page
// contract in landing-page/docs/demo-request-api.md exactly: one POST from the "Book a free
// Servd demo" popup, nested contact/restaurant/meeting, enums, and a requestId used for dedupe.

// --- enums (validated server-side; "anyone can call this endpoint directly") ---

var (
	restaurantTypes = set("fine_dining", "bar_or_lounge", "hotel", "cafe", "food_court", "other")
	tablesBuckets   = set("1-10", "11-25", "26-50", "51+")
	locationBuckets = set("1", "2-3", "4-10", "11+")
	planValues      = set("starter", "pro", "business") // null allowed = "Not sure yet"
	meetingModes    = set("video_call", "phone_call", "in_person")
	meetingTimes    = set("10:00", "11:30", "13:00", "14:30", "16:00")
	meetingTZ       = "Africa/Lagos"
	sourceValue     = "landing-page"
)

// CreateDemoRequestInput is the parsed request body (wire IN). Nullable fields are pointers so
// we can tell "absent/null" from "empty string" — the spec sends null for skipped answers.
type CreateDemoRequestInput struct {
	RequestID  string  `json:"requestId"`
	Source     string  `json:"source"`
	Contact    Contact `json:"contact"`
	Restaurant Restaurant `json:"restaurant"`
	Plan       *string `json:"plan"` // null = "Not sure yet"
	Meeting    Meeting `json:"meeting"`
}

type Contact struct {
	Name  string  `json:"name"`
	Email string  `json:"email"`
	Phone *string `json:"phone"` // nullable
}

type Restaurant struct {
	Name      string  `json:"name"`
	Type      string  `json:"type"`
	Tables    *string `json:"tables"`    // nullable
	Locations string  `json:"locations"`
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
	ID        string    `json:"id"`
	RequestID string    `json:"requestId"`
	Contact   Contact   `json:"contact"`
	Restaurant Restaurant `json:"restaurant"`
	Plan      *string   `json:"plan"`
	Meeting   Meeting   `json:"meeting"`
	Status    string    `json:"status"` // "booked"
	CreatedAt time.Time `json:"createdAt"`
}

// demoDoc is the Mongo document (row type). slotKey is the uniqueness key for double-booking
// detection; requestId is the idempotency key for retries.
type demoDoc struct {
	ID         string     `bson:"_id"`
	RequestID  string     `bson:"request_id"`
	Source     string     `bson:"source"`
	Contact    contactDoc `bson:"contact"`
	Restaurant restaurantDoc `bson:"restaurant"`
	Plan       *string    `bson:"plan"`
	Meeting    meetingDoc `bson:"meeting"`
	SlotKey    string     `bson:"slot_key"` // mode+startsAt — one booking per slot
	Status     string     `bson:"status"`
	TraceID    string     `bson:"trace_id"`
	CreatedAt  time.Time  `bson:"created_at"`
}

type contactDoc struct {
	Name  string  `bson:"name"`
	Email string  `bson:"email"`
	Phone *string `bson:"phone,omitempty"`
}
type restaurantDoc struct {
	Name      string  `bson:"name"`
	Type      string  `bson:"type"`
	Tables    *string `bson:"tables,omitempty"`
	Locations string  `bson:"locations"`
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
		ID:        d.ID,
		RequestID: d.RequestID,
		Contact:   Contact{Name: d.Contact.Name, Email: d.Contact.Email, Phone: d.Contact.Phone},
		Restaurant: Restaurant{Name: d.Restaurant.Name, Type: d.Restaurant.Type, Tables: d.Restaurant.Tables, Locations: d.Restaurant.Locations},
		Plan:      d.Plan,
		Meeting:   Meeting{Mode: d.Meeting.Mode, Date: d.Meeting.Date, Time: d.Meeting.Time, Timezone: d.Meeting.Timezone, StartsAt: d.Meeting.StartsAt},
		Status:    d.Status,
		CreatedAt: d.CreatedAt,
	}
}

func set(vals ...string) map[string]bool {
	m := make(map[string]bool, len(vals))
	for _, v := range vals {
		m[v] = true
	}
	return m
}

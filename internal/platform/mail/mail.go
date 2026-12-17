// Package mail renders Servd's demo booking emails: one to the person who booked, one to us.
// It only builds the messages. Sending them is up to the caller (see README.md).
package mail

import (
	"bytes"
	"embed"
	htmltpl "html/template"
	"net/url"
	"regexp"
	"strings"
	texttpl "text/template"
	"time"
)

//go:embed templates
var files embed.FS

var (
	htmlTemplates = htmltpl.Must(htmltpl.ParseFS(files, "templates/*.html"))
	textTemplates = texttpl.Must(texttpl.ParseFS(files, "templates/*.txt"))
)

// Booking holds the fields of a saved demo request (v2). Use "" for a skipped phone.
//
// v2 dropped the restaurant name and the plan. Tables is now a plain number as text ("18"),
// Locations is free text ("Lekki, Ikeja"), and Mode is one of phone_call / whatsapp / video_call
// / email. The Restaurant and Plan fields are retained only so older callers still compile; v2
// leaves them "" and the templates no longer show them.
type Booking struct {
	ID         string
	RequestID  string
	Source     string // "landing-page"
	Name       string
	Email      string
	Phone      string
	Restaurant string // v1 only; "" in v2
	Type       string // "restaurant", "cafe", "hotel", ...
	Tables     string // a number as text, e.g. "18", or ""
	Locations  string // free text, e.g. "Lekki, Ikeja"
	Plan       string // v1 only; "" in v2
	Mode       string // "phone_call", "whatsapp", "video_call", "email"
	StartsAt   time.Time
	CreatedAt  time.Time
}

// Config says where the images and the site live.
type Config struct {
	AssetBase string // public https folder holding assets/*.png, without a trailing slash
	SiteURL   string // https://getservd.io
	TeamEmail string // the inbox that runs demos, shown as the organiser in the calendar file
}

// Message is ready to hand to an email provider. Send HTML and Text, and attach Calendar
// as CalendarFile, because both emails mention it.
type Message struct {
	Subject  string
	HTML     string
	Text     string
	Calendar string
}

const (
	CalendarFile = "servd-demo.ics"
	CalendarType = "text/calendar; charset=utf-8; method=PUBLISH"
)

// demoLength matches "A 30-minute walkthrough" in the booking popup.
const demoLength = 30 * time.Minute

// Lagos is UTC+1 all year, so this needs no timezone data in the container.
var lagos = time.FixedZone("WAT", 60*60)

// CustomerEmail goes to the person who booked.
func CustomerEmail(b Booking, c Config) (Message, error) {
	v := newView(b, c)
	m, err := render("customer-email", "Your Servd demo: "+v.ShortWhen, v)
	m.Calendar = calendar(b, c, "Servd demo", v.ModeLabel, v.NextTitle+". "+v.NextBody)
	return m, err
}

// TeamEmail goes to the Servd team, with everything the visitor filled in.
// Set its Reply-To to the visitor's address.
func TeamEmail(b Booking, c Config) (Message, error) {
	v := newView(b, c)
	m, err := render("team-email", "New demo: "+v.Restaurant+", "+v.ShortWhen, v)
	phone := v.Phone
	if phone == "" {
		phone = "No phone number"
	}
	m.Calendar = calendar(b, c, "Servd demo: "+v.Restaurant, v.ModeLabel, v.Name+"\n"+v.Email+"\n"+phone)
	return m, err
}

func render(name, subject string, v view) (Message, error) {
	var h, t bytes.Buffer
	if err := htmlTemplates.ExecuteTemplate(&h, name+".html", v); err != nil {
		return Message{}, err
	}
	if err := textTemplates.ExecuteTemplate(&t, name+".txt", v); err != nil {
		return Message{}, err
	}
	return Message{Subject: subject, HTML: h.String(), Text: t.String()}, nil
}

// view is everything the templates can use.
type view struct {
	AssetBase htmltpl.URL
	SiteURL   string

	ID, RequestID, Source, Name, FirstName, Email, Phone, Restaurant string
	SafeFirstName, SafeRestaurant                                    string

	Month, Day, Weekday, LongDate, FullDate, Time, EndTime, ShortWhen, BookedAt string

	ModeLabel, ModeIcon, NextTitle, NextBody, TodoTitle, TodoBody string
	TypeLabel, TablesLabel, LocationsLabel, PlanLabel             string

	MailtoURL   string
	TelURL      htmltpl.URL
	WhatsAppURL string
}

func newView(b Booking, c Config) view {
	start := b.StartsAt.In(lagos)
	end := start.Add(demoLength)
	site := strings.TrimRight(c.SiteURL, "/")
	v := view{
		AssetBase:  htmltpl.URL(strings.TrimRight(c.AssetBase, "/")),
		SiteURL:    site,
		ID:         b.ID,
		RequestID:  oneLine(b.RequestID),
		Source:     label(sources, b.Source, "Not given"),
		Name:       oneLine(b.Name),
		Email:      oneLine(b.Email),
		Phone:      oneLine(b.Phone),
		Restaurant: oneLine(b.Restaurant),

		Month:     start.Format("Jan"),
		Day:       start.Format("2"),
		Weekday:   start.Format("Mon"),
		LongDate:  start.Format("Monday 2 January"),
		FullDate:  start.Format("Monday 2 January 2006"),
		Time:      start.Format("3:04 pm"),
		EndTime:   end.Format("3:04 pm"),
		ShortWhen: start.Format("Mon 2 Jan, 3:04 pm"),
		BookedAt:  b.CreatedAt.In(lagos).Format("Mon 2 Jan 2006, 3:04 pm"),

		TypeLabel:      label(types, b.Type, "Not given"),
		TablesLabel:    orNotGiven(oneLine(b.Tables)),
		LocationsLabel: orNotGiven(oneLine(b.Locations)),
		PlanLabel:      label(plans, b.Plan, "Not sure yet"),
	}
	v.FirstName = v.Name
	if f := strings.Fields(v.Name); len(f) > 0 {
		v.FirstName = f[0]
	}
	v.SafeFirstName = safe(v.FirstName, "there")
	v.SafeRestaurant = safe(v.Restaurant, "your restaurant")
	// v2 has no restaurant name: the team email headline and subject fall back to the booker's
	// name so they're never blank.
	if v.Restaurant == "" {
		v.Restaurant = v.Name
	}

	v.MailtoURL = "mailto:" + url.PathEscape(v.Email) + "?subject=" + url.PathEscape("Your Servd demo on "+v.LongDate)
	if v.Phone != "" {
		v.TelURL = htmltpl.URL("tel:" + dialable(v.Phone))
		if n := whatsAppNumber(v.Phone); n != "" {
			v.WhatsAppURL = "https://wa.me/" + n
		}
	}

	switch b.Mode {
	case "phone_call":
		v.ModeLabel, v.ModeIcon = "Phone call", "icon-phone"
		v.NextTitle, v.NextBody = "We'll call you", "Keep your phone close at "+v.Time+". We'll call "+v.Phone+"."
		v.TodoTitle, v.TodoBody = "Call "+v.FirstName+" at "+v.Time, "The number is "+v.Phone+"."
	case "whatsapp":
		v.ModeLabel, v.ModeIcon = "WhatsApp", "icon-phone"
		v.NextTitle, v.NextBody = "We'll message you on WhatsApp", "Look out for a WhatsApp message on "+v.Phone+" at "+v.Time+"."
		v.TodoTitle, v.TodoBody = "Message "+v.FirstName+" on WhatsApp at "+v.Time, "The number is "+v.Phone+"."
	case "email":
		v.ModeLabel, v.ModeIcon = "Email", "icon-video"
		v.NextTitle, v.NextBody = "We'll write to you", "We'll send everything to this email address at "+v.Time+"."
		v.TodoTitle, v.TodoBody = "Email "+v.FirstName, "Write to "+v.Email+" at "+v.Time+"."
	default: // video_call
		v.ModeLabel, v.ModeIcon = "Video call", "icon-video"
		v.NextTitle, v.NextBody = "We'll send your video link", "It will come to this email address before the call."
		v.TodoTitle, v.TodoBody = "Send the video link", "Email it to "+v.FirstName+" before the call."
	}
	return v
}

// orNotGiven returns s, or "Not given" when s is empty.
func orNotGiven(s string) string {
	if strings.TrimSpace(s) == "" {
		return "Not given"
	}
	return s
}

var (
	types = map[string]string{
		"restaurant": "Restaurant", "fine_dining": "Fine dining", "bar_or_lounge": "Bar or lounge",
		"hotel": "Hotel", "cafe": "Café", "food_court": "Food court", "other": "Other",
	}
	sources = map[string]string{"landing-page": "Demo popup on getservd.io"}
	// plans is retained for v1 rows still rendering; v2 bookings leave Plan empty.
	plans = map[string]string{"starter": "Starter plan", "pro": "Pro plan", "business": "Business plan"}
)

// label falls back to the raw value, so a new option still shows up before it is added here.
func label(m map[string]string, value, empty string) string {
	if value == "" {
		return empty
	}
	if l, ok := m[value]; ok {
		return l
	}
	return value
}

// oneLine removes line breaks and control characters, which could otherwise add headers to the subject.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || r == ' ' }), " ")
}

var linkLike = regexp.MustCompile(`(?i)://|www\.|@|[a-z0-9-]\.[a-z]{2,}`)

// safe swaps out text that a mail app could turn into a link. Anyone can call the booking endpoint with
// someone else's address, so without this our confirmation could carry a stranger's link to them.
func safe(s, fallback string) string {
	if s == "" || linkLike.MatchString(s) {
		return fallback
	}
	return s
}

func dialable(phone string) string {
	return strings.Map(func(r rune) rune {
		if r == '+' || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, phone)
}

// whatsAppNumber returns the number in wa.me form, or "" when the country isn't clear.
func whatsAppNumber(phone string) string {
	d := dialable(phone)
	switch {
	case strings.HasPrefix(d, "+") && len(d) >= 11:
		return strings.ReplaceAll(d, "+", "")
	case strings.HasPrefix(d, "234") && len(d) == 13:
		return d
	case strings.HasPrefix(d, "0") && len(d) == 11:
		return "234" + d[1:]
	}
	return ""
}

package mail

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var cfg = Config{AssetBase: "https://getservd.io/email", SiteURL: "https://getservd.io", TeamEmail: "team@example.com"}

func booking() Booking {
	return Booking{
		ID: "675d7c1e9f1b2a0012ab34cd", RequestID: "339ebd5e-a58a", Source: "landing-page", Name: "Adaeze Okafor", Email: "adaeze@example.com", Phone: "0803 000 0000",
		Restaurant: "Peppersoup Villa", Type: "cafe", Tables: "11-25", Locations: "1", Plan: "pro", Mode: "video_call",
		StartsAt:  time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC),
		CreatedAt: time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC),
	}
}

func both(t *testing.T, b Booking) (Message, Message) {
	t.Helper()
	c, err := CustomerEmail(b, cfg)
	if err != nil {
		t.Fatal(err)
	}
	n, err := TeamEmail(b, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c, n
}

func TestRenders(t *testing.T) {
	for _, mode := range []string{"video_call", "phone_call", "in_person"} {
		b := booking()
		b.Mode = mode
		c, n := both(t, b)
		for _, m := range []Message{c, n} {
			for _, body := range []string{m.HTML, m.Text} {
				if !strings.Contains(body, "Saturday 19 December") || !strings.Contains(body, "10:00 am to 10:30 am") {
					t.Errorf("%s: date or Lagos time missing", mode)
				}
				if strings.Contains(body, "ZgotmplZ") || strings.Contains(body, "<no value>") {
					t.Errorf("%s: broken template value", mode)
				}
			}
			if len(m.HTML) > 100_000 {
				t.Errorf("%s: %d bytes, Gmail cuts emails off at about 102 KB", mode, len(m.HTML))
			}
		}
	}
	c, n := both(t, booking())
	if c.Subject != "Your Servd demo: Sat 19 Dec, 10:00 am" || n.Subject != "New demo: Peppersoup Villa, Sat 19 Dec, 10:00 am" {
		t.Errorf("subjects: %q, %q", c.Subject, n.Subject)
	}
}

func TestHostileInput(t *testing.T) {
	b := booking()
	b.Name = "http://evil.example Win"
	b.Restaurant = "<script>x</script>\r\nBcc: a@evil.example"
	c, n := both(t, b)
	if strings.Contains(c.HTML+c.Text+c.Calendar, "evil") {
		t.Error("a stranger's link reached the confirmation email")
	}
	if strings.ContainsAny(n.Subject, "\r\n") {
		t.Error("line break in subject")
	}
	if strings.Contains(n.HTML, "<script") {
		t.Error("HTML was not escaped")
	}
}

func TestSafeKeepsRealNames(t *testing.T) {
	for _, s := range []string{"Adaeze", "Mr. Bigg's", "Café 1960", "O'Neill & Sons", "Mama Put No. 2"} {
		if safe(s, "x") != s {
			t.Errorf("%q was replaced", s)
		}
	}
}

func TestWhatsAppNumber(t *testing.T) {
	for in, want := range map[string]string{
		"0803 000 0000": "2348030000000", "+234 803 000 0000": "2348030000000", "2348030000000": "2348030000000",
		"+44 7700 900123": "447700900123", "12345": "", "": "",
	} {
		if got := whatsAppNumber(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestSkippedAnswers(t *testing.T) {
	b := booking()
	b.Mode, b.Phone, b.Tables, b.Plan = "phone_call", "", "", ""
	c, n := both(t, b)
	if !strings.Contains(c.Text, "Send us your phone number") || !strings.Contains(n.Text, "Get a phone number") {
		t.Error("a phone call without a number should ask for one")
	}
	if strings.Contains(n.HTML, "wa.me") || !strings.Contains(n.Text, "Phone number: Not given") || !strings.Contains(n.Text, "Plan they're looking at: Not sure yet") {
		t.Error("skipped answers are wrong")
	}
}

func TestTeamEmailHasTheWholeForm(t *testing.T) {
	_, n := both(t, booking())
	for _, want := range []string{
		"Adaeze Okafor", "Peppersoup Villa", "adaeze@example.com", "0803 000 0000",
		"Café", "11 to 25", "Locations", "Pro plan",
		"Saturday 19 December 2026", "10:00 am", "Video call",
		"Mon 14 Dec 2026, 12:00 pm", "Demo popup on getservd.io", "675d7c1e9f1b2a0012ab34cd", "339ebd5e-a58a",
	} {
		if !strings.Contains(n.HTML, want) || !strings.Contains(n.Text, want) {
			t.Errorf("%q is missing", want)
		}
	}
}

func TestCalendar(t *testing.T) {
	b := booking()
	b.Restaurant = "Mama Put, Café; " + strings.Repeat("é", 80) + "\r\nATTACH:https://evil.example"
	c, n := both(t, b)
	for _, m := range []Message{c, n} {
		for _, want := range []string{"BEGIN:VCALENDAR\r\n", "DTSTART:20261219T090000Z\r\n", "DTEND:20261219T093000Z\r\n", "END:VCALENDAR\r\n"} {
			if !strings.Contains(m.Calendar, want) {
				t.Errorf("%q is missing", want)
			}
		}
		for _, line := range strings.Split(m.Calendar, "\r\n") {
			if len(line) > 75 || !utf8.ValidString(line) || strings.ContainsAny(line, "\r\n") || strings.HasPrefix(line, "ATTACH") {
				t.Errorf("bad line: %q", line)
			}
		}
	}
	if !strings.Contains(strings.ReplaceAll(n.Calendar, "\r\n ", ""), `SUMMARY:Servd demo: Mama Put\, Café\; é`) {
		t.Error("summary was not escaped")
	}
}

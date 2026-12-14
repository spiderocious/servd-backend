package mail

import (
	"strings"
	"unicode/utf8"
)

// calendar builds an .ics file (RFC 5545) that Google Calendar, Apple Calendar and Outlook can all open.
func calendar(b Booking, c Config, title, place, notes string) string {
	const stamp = "20060102T150405Z"
	start := b.StartsAt.UTC()
	lines := []string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//Servd//Demo booking//EN",
		"METHOD:PUBLISH",
		"BEGIN:VEVENT",
		"UID:" + icsText(b.ID) + "@getservd.io", // the same booking never shows up twice
		"DTSTAMP:" + b.CreatedAt.UTC().Format(stamp),
		"DTSTART:" + start.Format(stamp),
		"DTEND:" + start.Add(demoLength).Format(stamp),
		"SUMMARY:" + icsText(title),
		"LOCATION:" + icsText(place),
		"DESCRIPTION:" + icsText(notes),
	}
	if c.TeamEmail != "" {
		lines = append(lines, "ORGANIZER;CN=Servd:mailto:"+c.TeamEmail)
	}
	lines = append(lines, "END:VEVENT", "END:VCALENDAR")

	var out strings.Builder
	for _, l := range lines {
		out.WriteString(fold(l) + "\r\n")
	}
	return out.String()
}

var icsEscape = strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\r\n", `\n`, "\n", `\n`, "\r", "")

func icsText(s string) string { return icsEscape.Replace(s) }

// fold breaks lines over 75 bytes, as the format requires, without splitting a character.
func fold(line string) string {
	var out strings.Builder
	width := 0
	for _, r := range line {
		n := utf8.RuneLen(r)
		if n < 0 {
			r, n = utf8.RuneError, 3
		}
		if width+n > 75 {
			out.WriteString("\r\n ")
			width = 1
		}
		out.WriteRune(r)
		width += n
	}
	return out.String()
}

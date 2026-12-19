package identity

import "strings"

// DeviceInfo is the request context captured when a session is created, for the signed-in-devices
// list (owner gap d). It is derived at the controller boundary (User-Agent + client IP) and threaded
// into login/signup → mintSession. All fields are best-effort: a blank one simply isn't shown.
type DeviceInfo struct {
	Label string // human device label parsed from the User-Agent, e.g. "iPhone · Safari"
	IP    string // client IP the request came from (for geo + audit); never shown raw to the owner
}

// deviceLabel turns a raw User-Agent into a short, human "<device> · <browser>" label for the
// sessions list. It is intentionally coarse — enough to recognise your own devices, no fingerprinting
// — and returns "" for an empty/unrecognised UA so the UI shows nothing rather than a junk string.
func deviceLabel(ua string) string {
	ua = strings.TrimSpace(ua)
	if ua == "" {
		return ""
	}
	device := deviceName(ua)
	browser := browserName(ua)
	switch {
	case device != "" && browser != "":
		return device + " · " + browser
	case device != "":
		return device
	case browser != "":
		return browser
	default:
		return ""
	}
}

func deviceName(ua string) string {
	switch {
	case strings.Contains(ua, "iPhone"):
		return "iPhone"
	case strings.Contains(ua, "iPad"):
		return "iPad"
	case strings.Contains(ua, "Android"):
		return "Android device"
	case strings.Contains(ua, "Macintosh") || strings.Contains(ua, "Mac OS"):
		return "Mac"
	case strings.Contains(ua, "Windows"):
		return "Windows PC"
	case strings.Contains(ua, "Linux") || strings.Contains(ua, "X11"):
		return "Linux"
	default:
		return ""
	}
}

// browserName prefers the real browser over the engine tokens every UA also carries (Chrome and Edge
// both include "Safari"; Edge includes "Chrome"), so order matters: check the more specific first.
func browserName(ua string) string {
	switch {
	case strings.Contains(ua, "Edg/") || strings.Contains(ua, "Edge/"):
		return "Edge"
	case strings.Contains(ua, "OPR/") || strings.Contains(ua, "Opera"):
		return "Opera"
	case strings.Contains(ua, "Firefox/"):
		return "Firefox"
	case strings.Contains(ua, "CriOS"):
		return "Chrome"
	case strings.Contains(ua, "Chrome/") || strings.Contains(ua, "Chromium"):
		return "Chrome"
	case strings.Contains(ua, "Safari/"):
		return "Safari"
	default:
		return ""
	}
}

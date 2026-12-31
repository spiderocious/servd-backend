// Package messages is the one message registry (RFC §4b): all human-facing strings
// (success + error + validation) are message keys resolved here — no inline literals in
// services or controllers. English-only today (en-NG default); adding a locale is adding a
// table, not changing code. A missing key is a boot-time error, surfaced loudly.
package messages

import (
	"fmt"
	"sync"
)

const DefaultLocale = "en-NG"

var (
	mu    sync.RWMutex
	table = map[string]map[string]string{ // locale -> key -> text
		DefaultLocale: {
			// platform / request
			"request.ok":                      "OK",
			"request.malformed":               "We couldn't read that request.",
			"request.too_large":               "That request is too large.",
			"request.unstorable":              "That contains a character we can't store.",
			"request.validation":              "Some fields need another look.",
			"request.not_found":               "Not found.",
			"request.rate_limited":            "Too many requests. Please wait a moment and try again.",
			"request.server_fault":            "Something went wrong on our end.",
			"request.idempotency_mismatch":    "This request was already made with different details.",
			"request.idempotency_missing":     "This action requires an Idempotency-Key header.",
			"request.idempotency_unavailable": "We can't safely process this right now. Please try again in a moment.",
			"request.unauthorized":            "Please sign in to continue.",
			"request.forbidden":               "You don't have permission to do that.",
			"request.feature_locked":          "Your plan doesn't include this feature.",
			"request.business_suspended":      "This business is suspended. Contact support.",
			// demo-request module
			"demo.booked":       "Your demo request is in — we'll send a confirmation shortly.",
			"demo.duplicate":    "We've already got this request — no need to send it again.",
			"demo.slot_taken":   "That time has just been taken. Pick another one and try again.",
			"demo.validation":   "Please check the details you entered.",
			"demo.availability": "Here are the times still open on that day.",
		},
	}
)

// Register adds or overrides a key for a locale (modules may register their own at init).
func Register(locale, key, text string) {
	mu.Lock()
	defer mu.Unlock()
	if table[locale] == nil {
		table[locale] = map[string]string{}
	}
	table[locale][key] = text
}

// Get resolves a key for a locale, falling back to the default locale. It never returns a
// generic "request failed": a truly missing key is a programming error we want to see, so
// it returns a visibly-marked string (and MustHave, used at boot, hard-fails instead).
func Get(locale, key string) string {
	mu.RLock()
	defer mu.RUnlock()
	if loc, ok := table[locale]; ok {
		if txt, ok := loc[key]; ok {
			return txt
		}
	}
	if txt, ok := table[DefaultLocale][key]; ok {
		return txt
	}
	return "[missing:" + key + "]"
}

// MustHave verifies every key exists in the default locale; call it at boot after all
// modules have registered. A missing key fails startup (RFC §4b.ii) rather than shipping
// a blank message to a user.
func MustHave(keys ...string) error {
	mu.RLock()
	defer mu.RUnlock()
	def := table[DefaultLocale]
	for _, k := range keys {
		if _, ok := def[k]; !ok {
			return fmt.Errorf("messages: required key %q missing from default locale %q", k, DefaultLocale)
		}
	}
	return nil
}

package business

import (
	"encoding/json"
	"strconv"
	"strings"
)

// #30 — Typed preferences schema. The Settings → Preferences tab used to round-trip an opaque jsonb
// blob ("looks saved, changes nothing"). This gives it a TYPED schema the backend owns and other
// modules can READ: the behavioural fields (auto-accept, guest tipping, target prep time, show-prep,
// show-sold-out) are consumed by order placement, the guest menu/checkout and the reports prep-time
// card — so flipping a toggle actually changes behaviour. Cosmetic fields (alert sound, email flags,
// appearance) are stored faithfully but not yet acted on server-side.
//
// The wire shape intentionally matches what the owner app already sends (so the FE keeps working): a
// flat object with these keys. Unknown keys are dropped on save; missing keys fall to defaults; the
// two "human string" fields the UI uses (prepTime like "20 mins", lateAfter like "25") are parsed to
// normalised integers the backend can act on, while the original display strings are preserved.

// Preferences is the typed settings object (#30). JSON tags mirror the owner Preferences tab exactly.
type Preferences struct {
	// Order alerts (cosmetic today; stored faithfully).
	Sound     bool   `json:"sound"`
	SoundName string `json:"soundName"`
	Repeat    bool   `json:"repeat"`
	FlagLate  bool   `json:"flagLate"`
	LateAfter string `json:"lateAfter"` // minutes as a string, e.g. "25" (UI select value)

	// Kitchen (behavioural).
	AutoAccept  bool   `json:"autoAccept"`  // read by order placement: auto-accept vs staff "Start preparing"
	PrintTicket bool   `json:"printTicket"` // read by the kitchen ticket flow
	PrepTime    string `json:"prepTime"`    // human target prep time, e.g. "20 mins" (UI input)
	ShowPrep    bool   `json:"showPrep"`    // guest menu: show prep times next to dishes

	// Guest menu (behavioural).
	Tips        bool `json:"tips"`        // guest checkout: allow adding a tip
	DefaultTip  int  `json:"defaultTip"`  // suggested tip percent (5/10/15)
	ShowSoldOut bool `json:"showSoldOut"` // guest menu: grey out sold-out dishes vs hide them

	// Email notifications (cosmetic today).
	Emails EmailPrefs `json:"emails"`

	// Staff & register security preferences (decision b — these moved here from the Security tab, as
	// they are business-wide preferences, not per-user account settings). Stored now; the behaviour
	// (refund approval gate, idle lock, new-device email) is a documented fast-follow.
	ManagerApprovalForRefunds bool `json:"managerApprovalForRefunds"`
	LockRegisterWhenIdle      bool `json:"lockRegisterWhenIdle"`
	NewDeviceAlerts           bool `json:"newDeviceAlerts"`

	// Payout settings (C-08 — Settings › Payouts). Stored faithfully and returned to the owner app; the
	// scheduler (AutoPayouts + PayoutSchedule), the minimum-payout check, manager-request gating and the
	// approver policy are a documented fast-follow — nothing here changes money movement yet.
	AutoPayouts               bool   `json:"autoPayouts"`
	PayoutSchedule            string `json:"payoutSchedule"` // daily_6am | weekdays_6am | weekly_mon_6am
	MinPayout                 int    `json:"minPayout"`      // naira; payouts below this wait
	ManagersCanRequestPayouts bool   `json:"managersCanRequestPayouts"`
	PayoutApprover            string `json:"payoutApprover"` // owners_only | owners_and_managers
	PayoutAlerts              bool   `json:"payoutAlerts"`

	// Tax display preferences (#29) — business-wide, READ by the guest menu (prices with tax included)
	// and by receipt rendering (round to naira, print tax numbers). Distinct from the per-rule tax
	// config in the tax module; these are presentation choices across the whole restaurant.
	ShowPricesWithTaxIncluded bool `json:"showPricesWithTaxIncluded"`
	RoundTaxToNearestNaira    bool `json:"roundTaxToNearestNaira"`
	PrintTaxNumbersOnReceipts bool `json:"printTaxNumbersOnReceipts"`
}

// EmailPrefs are the per-category email toggles.
type EmailPrefs struct {
	Daily   bool `json:"daily"`
	Weekly  bool `json:"weekly"`
	Payouts bool `json:"payouts"`
	News    bool `json:"news"`
}

// defaultPreferences are what a business starts with (and what a missing field falls back to). Matches
// the owner app's INITIAL constant so a fresh business and the UI agree.
func defaultPreferences() Preferences {
	return Preferences{
		Sound: true, SoundName: "Bell", Repeat: true,
		FlagLate: true, LateAfter: "25",
		AutoAccept: false, PrintTicket: true, PrepTime: "20 mins", ShowPrep: true,
		Tips: true, DefaultTip: 10, ShowSoldOut: true,
		Emails:                    EmailPrefs{Daily: true, Weekly: true, Payouts: true, News: false},
		ManagerApprovalForRefunds: false, LockRegisterWhenIdle: false, NewDeviceAlerts: false,
		AutoPayouts: true, PayoutSchedule: "daily_6am", MinPayout: 5000,
		ManagersCanRequestPayouts: true, PayoutApprover: "owners_only", PayoutAlerts: true,
	}
}

// targetPrepMinutes parses the human PrepTime ("20 mins", "20", "20 minutes") into whole minutes,
// backing the reports Avg-prep-time target (#16) and late-order flagging. 0 ⇒ unset/unparseable.
func (p Preferences) targetPrepMinutes() int {
	n := leadingInt(p.PrepTime)
	if n > 480 { // a kitchen timer of more than 8 hours is a typo, not a target: treat as unset (default applies)
		return 0
	}
	return n
}

// lateAfterMinutes parses LateAfter ("25") into whole minutes; 0 ⇒ unset.
func (p Preferences) lateAfterMinutes() int { return leadingInt(p.LateAfter) }

// leadingInt extracts the leading integer from a string like "20 mins" / "25" / "45 minutes".
func leadingInt(s string) int {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	n, err := strconv.Atoi(s[:end])
	if err != nil {
		return 0
	}
	return n
}

// parsePreferences decodes + normalises a settings payload into the typed schema: unknown keys are
// dropped (we decode only into Preferences), missing keys keep their defaults, and a few fields are
// clamped to valid values. It starts from defaults so a partial payload is always complete.
func parsePreferences(raw json.RawMessage) (Preferences, bool) {
	if len(raw) == 0 || !json.Valid(raw) {
		return Preferences{}, false
	}
	// Must be a JSON object, not an array/scalar.
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return Preferences{}, false
	}
	p := defaultPreferences()
	if err := json.Unmarshal(raw, &p); err != nil {
		return Preferences{}, false
	}
	p.normalise()
	return p, true
}

// normalise clamps/repairs fields so a stored preference set is always valid.
func (p *Preferences) normalise() {
	// DefaultTip must be one of the offered suggestions; anything else falls back to 10.
	switch p.DefaultTip {
	case 5, 10, 15:
	default:
		p.DefaultTip = 10
	}
	switch p.PayoutSchedule {
	case "daily_6am", "weekdays_6am", "weekly_mon_6am":
	default:
		p.PayoutSchedule = "daily_6am"
	}
	switch p.PayoutApprover {
	case "owners_only", "owners_and_managers":
	default:
		p.PayoutApprover = "owners_only"
	}
	if p.MinPayout < 0 {
		p.MinPayout = 0
	}
	p.SoundName = strings.TrimSpace(p.SoundName)
	if r := []rune(p.SoundName); len(r) > 40 {
		p.SoundName = string(r[:40])
	}
	if p.SoundName == "" {
		p.SoundName = "Bell"
	}
	// Keep the human strings but guarantee they parse to something sane for the behavioural reads.
	if p.targetPrepMinutes() <= 0 {
		p.PrepTime = "20 mins"
	}
	if p.lateAfterMinutes() <= 0 {
		p.LateAfter = "25"
	}
}

// toJSON serialises the typed preferences back to the jsonb storage string.
func (p Preferences) toJSON() string {
	b, _ := json.Marshal(p)
	return string(b)
}

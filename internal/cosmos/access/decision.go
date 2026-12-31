package access

import (
	"net/http"

	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/cosmos/denial"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Standing is the state that overrides every permission (RFC section 5, step 4).
type Standing struct {
	BusinessActive   bool   // false: restaurant suspended or deleted
	MembershipActive bool   // false: this person's access was disabled by the owner
	MembershipNote   string // the owner's note shown to a disabled person (D22-15); "" = default text
	Maintenance      bool   // platform maintenance mode
}

// ActiveStanding is the normal state.
func ActiveStanding() Standing { return Standing{BusinessActive: true, MembershipActive: true} }

// Entitlements is what the plan allows (RFC section 10). Features are on/off by plan feature key.
type Entitlements struct{ Features map[string]bool }

// Reason says why a decision went the way it did.
type Reason string

const (
	ReasonAllowed         Reason = "allowed"
	ReasonMissing         Reason = "missing_permission"
	ReasonNotEntitled     Reason = "not_entitled"
	ReasonDisabled        Reason = "membership_disabled"
	ReasonSuspended       Reason = "business_suspended"
	ReasonMaintenance     Reason = "maintenance"
	ReasonSeatLimit       Reason = "seat_limit"
	ReasonEscalation      Reason = "escalation"
	ReasonOutsideTenant   Reason = "outside_tenant"
	ReasonProtectedOwner  Reason = "owner_floor"
	ReasonUnknownPerm     Reason = "unknown_permission"
	ReasonCannotSelfGrant Reason = "self_change"
)

// Standing and plan refusals have their own codes, separate from the per-permission SV-PERM codes.
var (
	CodeMembershipDisabled = codes.New("SV-STANDING-ERR-0001", "standing.membership_disabled", codes.SevForbidden, http.StatusForbidden)
	CodeBusinessSuspended  = codes.New("SV-STANDING-ERR-0002", "standing.business_suspended", codes.SevForbidden, http.StatusForbidden)
	CodeMaintenance        = codes.New("SV-STANDING-ERR-0003", "standing.maintenance", codes.SevForbidden, http.StatusServiceUnavailable)
	CodeNotEntitled        = codes.FeatureLocked // SV-PLAN-ERR-0001, the platform's existing "plan lacks this feature" code
	CodeSeatLimit          = codes.New("SV-PLAN-ERR-0002", "plan.seat_limit", codes.SevBusinessRule, http.StatusConflict)
	CodeEscalation         = codes.New("SV-PERM-ERR-9001", "perm.escalation", codes.SevForbidden, http.StatusForbidden)
	CodeOutsideTenant      = codes.New("SV-PERM-ERR-9002", "perm.outside_tenant", codes.SevForbidden, http.StatusForbidden)
)

func init() {
	for k, v := range map[string]string{
		"standing.membership_disabled": "Your access to this restaurant has been paused.",
		"standing.business_suspended":  "This restaurant is suspended.",
		"standing.maintenance":         "Servd is down for maintenance. Please try again shortly.",
		"plan.seat_limit":              "You've reached the number of people your plan allows.",
		"perm.escalation":              "You can only give or change what you hold yourself.",
		"perm.outside_tenant":          "That belongs to a different restaurant.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

// Decision is the answer to "may this person do this now?".
type Decision struct {
	Allowed bool
	Perm    catalogue.Perm
	Effect  catalogue.Effect // how the caller should react when refused (the permission's own effect)
	Reason  Reason
	Code    codes.Code
	Note    string // owner's note for a disabled person
}

func refuse(perm catalogue.Perm, eff catalogue.Effect, r Reason, c codes.Code) Decision {
	return Decision{Perm: perm, Effect: eff, Reason: r, Code: c}
}

// Authorize answers one access question. Order matters (RFC section 5): standing overrides everything,
// then the plan (entitlement), then what the person actually holds.
func Authorize(held Set, perm catalogue.Perm, ent Entitlements, st Standing) Decision {
	cp, ok := catalogue.Get(perm)
	if !ok {
		return refuse(perm, catalogue.EffectGate, ReasonUnknownPerm, denial.Code(perm))
	}
	// sign-in rules and self-service sign-out stay available to explain a refusal (they are standing-exempt)
	if !st.MembershipActive && cp.Revocable {
		d := refuse(perm, catalogue.EffectGate, ReasonDisabled, CodeMembershipDisabled)
		d.Note = st.MembershipNote
		return d
	}
	if !st.BusinessActive && cp.Revocable {
		return refuse(perm, catalogue.EffectGate, ReasonSuspended, CodeBusinessSuspended)
	}
	if st.Maintenance && cp.Server && cp.Revocable {
		return refuse(perm, catalogue.EffectGate, ReasonMaintenance, CodeMaintenance)
	}
	if cp.Requires != "" && !ent.Features[cp.Requires] {
		return refuse(perm, catalogue.EffectUpsell, ReasonNotEntitled, CodeNotEntitled)
	}
	if !held.Has(perm) {
		return refuse(perm, cp.Effect, ReasonMissing, denial.Code(perm))
	}
	return Decision{Allowed: true, Perm: perm, Effect: cp.Effect, Reason: ReasonAllowed}
}

// Seats counts how many of the given held-sets include a permission (a person who can open the Waiter app
// uses a waiter seat, D22-16).
func Seats(members []Set, perm catalogue.Perm) int {
	n := 0
	for _, m := range members {
		if m.Has(perm) {
			n++
		}
	}
	return n
}

// CheckSeat decides whether one more person may get a seat-bound permission. limit < 0 means unlimited.
// Existing holders are never touched (D22-10): this only gates NEW grants.
func CheckSeat(perm catalogue.Perm, current, limit int) Decision {
	if limit < 0 || current < limit {
		return Decision{Allowed: true, Perm: perm, Effect: catalogue.EffectMeter, Reason: ReasonAllowed}
	}
	return refuse(perm, catalogue.EffectMeter, ReasonSeatLimit, CodeSeatLimit)
}

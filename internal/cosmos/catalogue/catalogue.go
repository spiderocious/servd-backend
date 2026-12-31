// Package catalogue is the single source of truth for every permission in Servd (sprint 022, Cosmos).
//
// The permissions live in catalogue.json. `go run ./cmd/cosmosgen` regenerates catalogue_gen.go (typed
// constants + the table) and assigns each NEW permission a stable code number; existing numbers are never
// changed or reused, because the number is both the denial code (SV-PERM-ERR-nnnn) and the bit position
// in the access token's permission bitset. Hand-edit catalogue.json, never catalogue_gen.go.
package catalogue

import "sort"

// Perm is a permission key such as "order.cancel".
type Perm string

// Effect is how a refusal should look (RFC section 9). Set per permission.
type Effect string

const (
	EffectGate    Effect = "gate"    // bounce from a route, app or login with a message
	EffectLock    Effect = "lock"    // control visible; click explains why not
	EffectDisable Effect = "disable" // control greyed, no click
	EffectHide    Effect = "hide"    // not rendered
	EffectRedact  Effect = "redact"  // value masked
	EffectMeter   Effect = "meter"   // plan count limit reached
	EffectUpsell  Effect = "upsell"  // plan lacks the feature
)

// Kind classifies what a permission governs.
type Kind string

const (
	KindGate     Kind = "gate"
	KindView     Kind = "view"
	KindAct      Kind = "act"
	KindField    Kind = "field"
	KindQuery    Kind = "query"
	KindExport   Kind = "export"
	KindSelf     Kind = "self"
	KindFeature  Kind = "feature"
	KindQuota    Kind = "quota"
	KindStanding Kind = "standing"
)

// Permission is one catalogue entry.
type Permission struct {
	Key       Perm
	Label     string
	Kind      Kind
	Domain    string
	Apps      []string
	Effect    Effect
	CodeNo    int    // stable: denial code number AND bit position in the token bitset (1-based)
	Server    bool   // enforced by the API (false = a screen-only control)
	Grantable bool   // false for search/filter/sort controls that ride on their screen's view permission (D22-5)
	Baseline  bool   // granted to every active membership (revocable unless Revocable is false)
	Revocable bool   // false: sign-in rules, never switched off per person (D22-36)
	Protected bool   // owner floor: cannot be removed from the Owner role by anyone (D22-8)
	Requires  string // plan feature that must be on for this permission to work (entitlement); "" = none
}

// All returns the whole catalogue ordered by CodeNo.
func All() []Permission { return all }

// Get looks a permission up by key.
func Get(k Perm) (Permission, bool) {
	p, ok := byKey[k]
	return p, ok
}

// MustGet is Get for keys known at compile time (the generated constants).
func MustGet(k Perm) Permission {
	p, ok := byKey[k]
	if !ok {
		panic("catalogue: unknown permission " + string(k))
	}
	return p
}

// MaxCodeNo is the highest assigned code number (the bitset length in bits).
func MaxCodeNo() int { return maxNo }

// Version identifies the catalogue shape a token was minted under. It changes whenever a permission is
// added, so a token issued before the change is re-resolved at its next refresh.
func Version() int { return maxNo }

var (
	byKey map[Perm]Permission
	byNo  map[int]Permission
	maxNo int
)

func init() {
	byKey = make(map[Perm]Permission, len(all))
	byNo = make(map[int]Permission, len(all))
	for _, p := range all {
		byKey[p.Key] = p
		byNo[p.CodeNo] = p
		if p.CodeNo > maxNo {
			maxNo = p.CodeNo
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].CodeNo < all[j].CodeNo })
}

// ByCodeNo looks a permission up by its code number (bit position).
func ByCodeNo(n int) (Permission, bool) { p, ok := byNo[n]; return p, ok }

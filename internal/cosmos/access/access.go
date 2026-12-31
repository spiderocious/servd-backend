// Package access is the Cosmos authorization engine's pure core (sprint 022 RFC sections 4, 5, 9, 10):
// who holds which permissions (roles by reference, per-person extras and removals, the baseline and the
// owner floor), and whether one permission is allowed right now (standing, then entitlement, then held).
// It does no I/O: the data layer feeds it, so every rule is a plain, fast unit test.
package access

import (
	"servd/backend/internal/cosmos/catalogue"
)

// Assignment is what a membership has been given: the permission lists of its roles (held by reference,
// so editing a role changes every holder), plus one-off extras and removals (D22-3).
type Assignment struct {
	Roles    [][]catalogue.Perm
	Extras   []catalogue.Perm
	Removals []catalogue.Perm
}

// ResolveOpts adjusts Resolve for the kind of membership.
type ResolveOpts struct {
	// Owner marks the Owner role: its protected permissions (the owner floor, D22-8) cannot be removed.
	Owner bool
}

// Resolve computes the permissions a membership holds:
//
//	held = (union of role permissions) + extras - removals, plus the baseline for every active membership.
//
// A removal always wins over a role or an extra (D22-3). Baseline permissions are revocable by removal
// except the sign-in rules (D22-36). On an Owner membership the protected permissions can never be removed.
func Resolve(a Assignment, opt ResolveOpts) Set {
	held := Set{}
	for _, role := range a.Roles {
		for _, p := range role {
			held.Add(p)
		}
	}
	for _, p := range a.Extras {
		held.Add(p)
	}
	for _, cp := range catalogue.All() {
		if cp.Baseline {
			held.Add(cp.Key)
		}
	}
	// D22-5: search / filter / sort / date pickers are not granted one by one. A person who holds any screen or
	// action permission in a domain gets that domain's query permissions with it.
	domains := map[string]bool{}
	for _, cp := range catalogue.All() {
		if cp.Grantable && !cp.Baseline && cp.Kind != catalogue.KindQuery && held.Has(cp.Key) {
			domains[cp.Domain] = true
		}
	}
	for _, cp := range catalogue.All() {
		if cp.Kind == catalogue.KindQuery && domains[cp.Domain] {
			held.Add(cp.Key)
		}
	}
	for _, p := range a.Removals {
		cp, ok := catalogue.Get(p)
		if !ok {
			continue
		}
		if !cp.Revocable {
			continue // sign-in rules are controlled by disabling access, not by a removal
		}
		if opt.Owner && cp.Protected {
			continue // the owner floor
		}
		held.Remove(p)
	}
	if opt.Owner {
		for _, cp := range catalogue.All() {
			if cp.Protected {
				held.Add(cp.Key)
			}
		}
	}
	return held
}

// CanGrant is the granting rule (D22-28): a person may grant, remove or assign only what they hold. It
// returns false if ANY of the permissions is not in the grantor's set. The owner holds everything.
func CanGrant(grantor Set, perms ...catalogue.Perm) bool {
	for _, p := range perms {
		if !grantor.Has(p) {
			return false
		}
	}
	return true
}

// Ungrantable lists the permissions in a request that the grantor does not hold (for the error message).
func Ungrantable(grantor Set, perms ...catalogue.Perm) []catalogue.Perm {
	var out []catalogue.Perm
	for _, p := range perms {
		if !grantor.Has(p) {
			out = append(out, p)
		}
	}
	return out
}

package identity

import (
	"sort"
	"strings"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/httpx"
)

// Staff apps a role can be allowed into (sprint 020 A-02). These are the app SLUGS the handoff uses
// (?target=<slug>); owner/admin are audiences of their own and are not role-selectable.
const (
	AppKitchen = "kitchen"
	AppWaiter  = "waiter"
)

// StaffApps is the closed set a role's `apps` may contain.
var StaffApps = []string{AppKitchen, AppWaiter}

// appsOrEmpty never returns nil, so JSON/SQL always see an array.
func appsOrEmpty(apps []string) []string {
	if apps == nil {
		return []string{}
	}
	return apps
}

// normaliseApps lower-cases, drops unknown slugs and duplicates, and sorts. ok=false when the caller sent
// something that isn't a known staff app (so it surfaces as a validation error instead of being silently
// dropped).
func normaliseApps(in []string) (out []string, ok bool) {
	seen := map[string]bool{}
	ok = true
	for _, raw := range in {
		a := strings.ToLower(strings.TrimSpace(raw))
		if a != AppKitchen && a != AppWaiter {
			ok = false
			continue
		}
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	sort.Strings(out)
	return out, ok
}

// defaultAppsForPerms is what a custom role gets when the owner doesn't choose: the kitchen and waiter
// boards both read orders (take-orders), so a role that can take orders may open either; one that can't
// (a cashier-style role) gets the waiter app only.
func defaultAppsForPerms(perms []string) []string {
	k, w := auth.HasPerm(perms, "app.kitchen.open"), auth.HasPerm(perms, "app.waiter.open")
	switch {
	case k && w:
		return []string{AppKitchen, AppWaiter}
	case k:
		return []string{AppKitchen}
	}
	return []string{AppWaiter}
}

func hasApp(apps []string, app string) bool {
	for _, a := range apps {
		if a == app {
			return true
		}
	}
	return false
}

// routeStaffApp decides where a staff account's sign-in goes, from its ROLE's `apps` (A-02):
//   - the requested app is one of the role's apps → stay (corrected = "");
//   - it isn't, and the role has exactly one app → correct to that app;
//   - it isn't and the role has several (or none) → ambiguous: ok=false, the caller falls back to the
//     pick-an-app interstitial / hard mismatch instead of guessing.
func routeStaffApp(roleApps []string, requested string) (corrected string, ok bool) {
	if hasApp(roleApps, requested) {
		return "", true
	}
	if len(roleApps) == 1 {
		return roleApps[0], true
	}
	return "", false
}

// resolveRoleApps turns the caller's `apps` into the stored set. nil (field omitted) ⇒ the permission-based
// default; an explicit list is validated: only known staff apps, and at least one — a staff role that can
// open no app could never sign in anywhere.
func resolveRoleApps(in []string, perms []string) ([]string, *httpx.Failure) {
	if in == nil {
		return defaultAppsForPerms(perms), nil
	}
	apps, ok := normaliseApps(in)
	if !ok {
		f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{"apps": "must be kitchen and/or waiter"})
		return nil, &f
	}
	if len(apps) == 0 {
		f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{"apps": "pick at least one app"})
		return nil, &f
	}
	return apps, nil
}

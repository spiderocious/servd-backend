// Package templates holds the built-in role templates (sprint 022 RFC section 13): Owner, Manager,
// Cashier, Kitchen, Waiter for a restaurant, the four operator roles for Servd, and the Partner role.
// templates.json is the source (explicit permission keys, reviewable); a restaurant gets a copy of each
// template at signup, and "Reset to default" re-copies the current version (D22-14).
package templates

import (
	_ "embed"
	"encoding/json"
	"sort"

	"servd/backend/internal/cosmos/catalogue"
)

//go:embed templates.json
var raw []byte

//go:embed legacy.json
var legacyRaw []byte

var legacy map[string][]string

// Legacy expands one of the old 15 permission names (take-orders, edit-menus, ...) into the new keys it
// stood for. Used while old route wiring and old tokens are still around, and by the migration tests.
func Legacy(name string) ([]catalogue.Perm, bool) {
	ks, ok := legacy[name]
	if !ok {
		return nil, false
	}
	out := make([]catalogue.Perm, len(ks))
	for i, k := range ks {
		out[i] = catalogue.Perm(k)
	}
	return out, true
}

// Template is one built-in role.
type Template struct {
	Key         string
	Name        string
	Kind        string // owner | builtin
	Permissions []catalogue.Perm
}

type file struct {
	Version  int `json:"version"`
	Business map[string]entry
	Platform map[string]entry
	Partner  map[string]entry
}
type entry struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Permissions []string `json:"permissions"`
}

var (
	business, platform, partner map[string]Template
	version                     int
)

func init() {
	if err := json.Unmarshal(legacyRaw, &legacy); err != nil {
		panic("templates: legacy.json: " + err.Error())
	}
	var f file
	if err := json.Unmarshal(raw, &f); err != nil {
		panic("templates: " + err.Error())
	}
	version = f.Version
	conv := func(m map[string]entry) map[string]Template {
		out := map[string]Template{}
		for k, e := range m {
			t := Template{Key: k, Name: e.Name, Kind: e.Kind}
			for _, p := range e.Permissions {
				if _, ok := catalogue.Get(catalogue.Perm(p)); !ok {
					panic("templates: " + k + " names unknown permission " + p)
				}
				t.Permissions = append(t.Permissions, catalogue.Perm(p))
			}
			out[k] = t
		}
		return out
	}
	business, platform, partner = conv(f.Business), conv(f.Platform), conv(f.Partner)
}

// Version is the template-set version stored on each seeded role (for Reset to default).
func Version() int { return version }

// Business returns a restaurant template by key (owner, manager, cashier, kitchen, waiter).
func Business(key string) (Template, bool) { t, ok := business[key]; return t, ok }

// BusinessSet lists the restaurant templates, owner first then by name.
func BusinessSet() []Template { return list(business, "owner") }

// Platform returns an operator template (super_admin, support, finance_ops, read_only).
func Platform(key string) (Template, bool) { t, ok := platform[key]; return t, ok }

// PlatformSet lists the operator templates.
func PlatformSet() []Template { return list(platform, "super_admin") }

// Partner returns the partner template.
func Partner() Template { return partner["partner"] }

func list(m map[string]Template, first string) []Template {
	out := make([]Template, 0, len(m))
	for _, t := range m {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key == first || out[j].Key == first {
			return out[i].Key == first
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Strings converts permissions to their keys (for storing in roles.permissions).
func Strings(ps []catalogue.Perm) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = string(p)
	}
	return out
}

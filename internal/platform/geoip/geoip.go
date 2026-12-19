// Package geoip resolves a client IP to a coarse human location ("Lagos, NG") for the signed-in
// devices list (owner Settings → Security). It is deliberately tiny and pluggable: the login path
// holds a Resolver interface, never a concrete provider, so the real geo source can be swapped (or
// left off) per the RFC's "every external dependency behind an interface + a mock" rule.
//
// Privacy posture: resolving a location means sending the user's IP to a geo source, so the DEFAULT
// is NewNoop — it resolves nothing and the session's location stays null until a real provider is
// deliberately configured. The UI renders only what is present and never fabricates a location, so a
// no-op resolver degrades cleanly (device label + last-used still show).
package geoip

import (
	"context"
	"log/slog"
)

// Resolver turns a client IP into a short human location label, or "" when it cannot (private/LAN
// IP, lookup miss, or no provider configured). It must never return an error for an unresolvable IP
// — an empty string is the "unknown location" signal; an error is reserved for a genuine provider
// fault the caller may log. Resolving location must never block or fail a login.
type Resolver interface {
	// Lookup returns a location label for ip ("Lagos, NG"), or "" if unknown. Implementations should
	// treat a private, loopback or empty IP as unknown and return "" without calling out.
	Lookup(ctx context.Context, ip string) (string, error)
	Name() string
}

// noopResolver is the default: it resolves nothing. Used when no geo provider is configured, which
// is the state today — location is an opt-in enrichment, not a dependency sign-in relies on.
type noopResolver struct{ log *slog.Logger }

// NewNoop returns a Resolver that never looks anything up (every IP → ""). Pass the app logger (or
// nil for a silent one). This is the safe default: no user IP leaves the building.
func NewNoop(log *slog.Logger) Resolver {
	if log == nil {
		log = slog.Default()
	}
	return &noopResolver{log: log}
}

func (n *noopResolver) Name() string { return "noop" }

func (n *noopResolver) Lookup(_ context.Context, _ string) (string, error) { return "", nil }

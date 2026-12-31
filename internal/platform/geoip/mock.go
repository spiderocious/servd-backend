package geoip

import "context"

// mockResolver returns a fixed, scripted location for every IP — for tests and local dev, and as the
// admin-selectable "mock" provider (provider.geoip = mock). It never calls out, so it is safe
// everywhere. Default label is "Lagos, NG" unless overridden.
type mockResolver struct{ label string }

// NewMock returns a resolver that always yields label (or "Lagos, NG" when label is ""). It ignores
// a private/loopback IP the same way a real resolver would, returning "" for those.
func NewMock(label string) Resolver {
	if label == "" {
		label = "Lagos, NG"
	}
	return &mockResolver{label: label}
}

func (m *mockResolver) Name() string { return "mock" }

func (m *mockResolver) Lookup(_ context.Context, ip string) (string, error) {
	if isPrivateOrEmpty(ip) {
		return "", nil
	}
	return m.label, nil
}

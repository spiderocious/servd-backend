// Package providers is the provider abstraction + registry (RFC §4f). Each external capability
// is a narrow Go interface with a real impl AND a scriptable mock. A registry resolves the active
// impl at call time from the runtime config store — GLOBAL scope (one active impl per capability,
// platform-wide; 1g.ii). Callers hold the interface and never name a concrete provider, so adding
// or switching one is config, not code.
//
// The resolver takes a ctx so a per-restaurant override could be layered on later without caller
// changes; v1 ignores tenant and returns the global selection.
package providers

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"servd/backend/internal/platform/configstore"

	"github.com/google/uuid"
)

// Capability names the config keys the registry reads (config_entries, seeded in migration 0001).
const (
	KeyPayment = "provider.payment"
	KeyOTP     = "provider.otp"
	KeyEmail   = "provider.email"
	KeyVision  = "provider.vision" // Deprecated (RFC-002): folded into KeyAI; kept one release, not switchable.
	KeyAI      = "provider.ai"
	KeyStorage = "provider.storage"
	KeyGeoIP   = "provider.geoip" // sign-in location (noop default | mock | ipapi), sprint 019 F4
)

// Registry resolves the active impl for each capability from the config store. Impls are
// registered by name at wiring time; selection is read (and cached) per request.
type Registry struct {
	cfg *configstore.Store

	mu      sync.RWMutex
	otp     map[string]OtpSender
	email   map[string]Emailer
	payment map[string]PaymentProvider
	vision  map[string]MenuVision
	ai      map[string]AIProvider
	storage map[string]BlobStorage
	geo     map[string]GeoResolver
}

// GeoResolver turns a client IP into a short human location ("Lagos, NG") or "" when unknown. It is
// the registry's view of a geo provider (platform/geoip's resolvers satisfy it). Resolving must never
// block or fail a login — "" is the "unknown" signal; an error is only a genuine provider fault.
type GeoResolver interface {
	Lookup(ctx context.Context, ip string) (string, error)
	Name() string
}

// NewRegistry builds an empty registry bound to the config store.
func NewRegistry(cfg *configstore.Store) *Registry {
	return &Registry{
		cfg:     cfg,
		otp:     map[string]OtpSender{},
		email:   map[string]Emailer{},
		payment: map[string]PaymentProvider{},
		vision:  map[string]MenuVision{},
		ai:      map[string]AIProvider{},
		storage: map[string]BlobStorage{},
		geo:     map[string]GeoResolver{},
	}
}

// --- registration (wiring time) ---

func (r *Registry) RegisterOtp(name string, s OtpSender) { r.set(func() { r.otp[name] = s }) }
func (r *Registry) RegisterEmail(name string, e Emailer) { r.set(func() { r.email[name] = e }) }
func (r *Registry) RegisterPayment(name string, p PaymentProvider) {
	r.set(func() { r.payment[name] = p })
}
func (r *Registry) RegisterVision(name string, v MenuVision)   { r.set(func() { r.vision[name] = v }) }
func (r *Registry) RegisterAI(name string, a AIProvider)       { r.set(func() { r.ai[name] = a }) }
func (r *Registry) RegisterStorage(name string, s BlobStorage) { r.set(func() { r.storage[name] = s }) }
func (r *Registry) RegisterGeo(name string, g GeoResolver)     { r.set(func() { r.geo[name] = g }) }

func (r *Registry) set(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn()
}

// --- resolution (call time) ---

// OTP returns the active OtpSender (global selection). Errors if the configured name has no
// registered impl — a misconfiguration we want loud, not silent.
func (r *Registry) OTP(ctx context.Context) (OtpSender, error) {
	name := r.cfg.GetString(ctx, KeyOTP, "mock", nil, nil)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if impl, ok := r.otp[name]; ok {
		return impl, nil
	}
	return nil, fmt.Errorf("providers: no OTP impl registered for %q", name)
}

// Email returns the active Emailer (global selection).
func (r *Registry) Email(ctx context.Context) (Emailer, error) {
	name := r.cfg.GetString(ctx, KeyEmail, "resend", nil, nil)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if impl, ok := r.email[name]; ok {
		return impl, nil
	}
	return nil, fmt.Errorf("providers: no Email impl registered for %q", name)
}

// GeoIP returns the active geo resolver (global selection, default "noop"). Unlike the other
// capabilities it NEVER errors: location is enrichment, not a dependency sign-in relies on, so an
// absent/unregistered selection falls back to a no-op resolver (location stays "").
func (r *Registry) GeoIP(ctx context.Context) GeoResolver {
	name := r.cfg.GetString(ctx, KeyGeoIP, "noop", nil, nil)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if impl, ok := r.geo[name]; ok {
		return impl
	}
	if impl, ok := r.geo["noop"]; ok {
		return impl
	}
	return noopGeo{}
}

// noopGeo is the last-resort resolver if even "noop" was never registered — resolves nothing.
type noopGeo struct{}

func (noopGeo) Name() string                                   { return "noop" }
func (noopGeo) Lookup(context.Context, string) (string, error) { return "", nil }

// Payment returns the active PaymentProvider (global selection).
func (r *Registry) Payment(ctx context.Context) (PaymentProvider, error) {
	name := r.cfg.GetString(ctx, KeyPayment, "mock", nil, nil)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if impl, ok := r.payment[name]; ok {
		return impl, nil
	}
	return nil, fmt.Errorf("providers: no Payment impl registered for %q", name)
}

// PaymentNamed resolves a SPECIFIC registered PaymentProvider by name, regardless of which one is
// currently globally active (sprint 016). The subscription renewal scheduler uses this so a recurring
// charge always hits the provider the subscription's card was set up on — never whichever provider
// happens to be active platform-wide. Errors (never panics) if the name isn't registered, e.g. a
// provider whose API key was removed after a subscription was set up on it: the caller treats that as
// a transient charge failure (dunning), not a crash. An empty name falls back to the active provider.
func (r *Registry) PaymentNamed(ctx context.Context, name string) (PaymentProvider, error) {
	if name == "" {
		return r.Payment(ctx)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if impl, ok := r.payment[name]; ok {
		return impl, nil
	}
	return nil, fmt.Errorf("providers: no Payment impl registered for %q", name)
}

// Vision returns the active MenuVision impl (global selection).
func (r *Registry) Vision(ctx context.Context) (MenuVision, error) {
	name := r.cfg.GetString(ctx, KeyVision, "mock", nil, nil)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if impl, ok := r.vision[name]; ok {
		return impl, nil
	}
	return nil, fmt.Errorf("providers: no Vision impl registered for %q", name)
}

// AI returns the active AIProvider impl (global selection, RFC-002). Reads provider.ai (default
// "mock"). Callers go through AIService, which calls this — no caller resolves the provider directly.
func (r *Registry) AI(ctx context.Context) (AIProvider, error) {
	name := r.cfg.GetString(ctx, KeyAI, "mock", nil, nil)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if impl, ok := r.ai[name]; ok {
		return impl, nil
	}
	return nil, fmt.Errorf("providers: no AI impl registered for %q", name)
}

// Storage returns the active BlobStorage impl (global selection, FLAG-14).
func (r *Registry) Storage(ctx context.Context) (BlobStorage, error) {
	name := r.cfg.GetString(ctx, KeyStorage, "mock", nil, nil)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if impl, ok := r.storage[name]; ok {
		return impl, nil
	}
	return nil, fmt.Errorf("providers: no Storage impl registered for %q", name)
}

// --- introspection (admin console, RFC §7c) ---

// capabilityKeys maps the four capabilities to their config keys + built-in default. The admin
// provider-switching console reads this to know what it can switch and to what.
var capabilityKeys = map[string]struct {
	key, def string
}{
	"payment": {KeyPayment, "mock"},
	"otp":     {KeyOTP, "mock"},
	"email":   {KeyEmail, "resend"},
	"ai":      {KeyAI, "mock"},
	"storage": {KeyStorage, "mock"},
}

// Capabilities returns the capability names in a stable order. "vision" is RETIRED as a switchable
// capability (RFC-002) — folded into "ai"; the provider.vision config row lingers one release but the
// admin console switches "ai".
func Capabilities() []string { return []string{"payment", "otp", "email", "ai", "storage"} }

// Capabilities (method form) lets a *Registry satisfy a consumer interface that expects it as a
// method (e.g. the admin provider-switching seam) without the caller importing the package func.
func (r *Registry) Capabilities() []string { return Capabilities() }

// RegisteredNames returns the registered impl names for a capability, sorted. Empty for an unknown
// capability. These are the only values Switch will accept.
func (r *Registry) RegisteredNames(capability string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var m []string
	switch capability {
	case "payment":
		for n := range r.payment {
			m = append(m, n)
		}
	case "otp":
		for n := range r.otp {
			m = append(m, n)
		}
	case "email":
		for n := range r.email {
			m = append(m, n)
		}
	case "ai":
		for n := range r.ai {
			m = append(m, n)
		}
	case "storage":
		for n := range r.storage {
			m = append(m, n)
		}
	}
	sort.Strings(m)
	return m
}

// Active returns the currently-selected impl name for a capability (the config value or its
// default). Empty for an unknown capability.
func (r *Registry) Active(ctx context.Context, capability string) string {
	ck, ok := capabilityKeys[capability]
	if !ok {
		return ""
	}
	return r.cfg.GetString(ctx, ck.key, ck.def, nil, nil)
}

// Switch sets the global active impl for a capability. It rejects a name with no registered impl
// (a misconfiguration we refuse rather than apply). updatedBy is the admin who made the change.
func (r *Registry) Switch(ctx context.Context, capability, name string, updatedBy *uuid.UUID) error {
	ck, ok := capabilityKeys[capability]
	if !ok {
		return fmt.Errorf("providers: unknown capability %q", capability)
	}
	known := false
	for _, n := range r.RegisteredNames(capability) {
		if n == name {
			known = true
			break
		}
	}
	if !known {
		return fmt.Errorf("providers: no %s impl registered for %q", capability, name)
	}
	return r.cfg.Set(ctx, configstore.ScopeGlobal, nil, ck.key, name, updatedBy)
}

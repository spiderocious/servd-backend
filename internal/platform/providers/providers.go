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
	"sync"

	"servd/backend/internal/platform/configstore"
)

// Capability names the config keys the registry reads (config_entries, seeded in migration 0001).
const (
	KeyPayment = "provider.payment"
	KeyOTP     = "provider.otp"
	KeyEmail   = "provider.email"
	KeyVision  = "provider.vision"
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
}

// NewRegistry builds an empty registry bound to the config store.
func NewRegistry(cfg *configstore.Store) *Registry {
	return &Registry{
		cfg:     cfg,
		otp:     map[string]OtpSender{},
		email:   map[string]Emailer{},
		payment: map[string]PaymentProvider{},
		vision:  map[string]MenuVision{},
	}
}

// --- registration (wiring time) ---

func (r *Registry) RegisterOtp(name string, s OtpSender)        { r.set(func() { r.otp[name] = s }) }
func (r *Registry) RegisterEmail(name string, e Emailer)        { r.set(func() { r.email[name] = e }) }
func (r *Registry) RegisterPayment(name string, p PaymentProvider) { r.set(func() { r.payment[name] = p }) }
func (r *Registry) RegisterVision(name string, v MenuVision)    { r.set(func() { r.vision[name] = v }) }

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

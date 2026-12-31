package geoip

import "context"

// FromRegistry adapts the provider registry's per-call geo selection to the Resolver interface the
// login path holds. `pick` returns the active resolver for the current request (the registry reads
// config_entries provider.geoip and hands back noop/mock/ipapi). This keeps GeoIP a first-class,
// admin-switchable provider while identity still depends only on the Resolver interface.
func FromRegistry(pick func(ctx context.Context) Resolver) Resolver {
	return registryAdapter{pick: pick}
}

type registryAdapter struct {
	pick func(ctx context.Context) Resolver
}

func (a registryAdapter) Name() string { return "registry" }

func (a registryAdapter) Lookup(ctx context.Context, ip string) (string, error) {
	r := a.pick(ctx)
	if r == nil {
		return "", nil
	}
	return r.Lookup(ctx, ip)
}

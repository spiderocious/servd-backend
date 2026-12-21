package payout

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/providers"

	goredis "github.com/redis/go-redis/v9"
)

// StaticBanks serves the fixed NIP list (providers.StaticBanks). It is the fallback when the live
// provider list can't be read, and what tests inject.
type StaticBanks struct{}

func (StaticBanks) List(ctx context.Context) []providers.Bank { return providers.StaticBanks() }

// Bank lists change rarely, so the provider is asked at most once a day. The list is cached in Redis
// under two keys: a fresh copy (banksTTL) that short-circuits the provider call, and a longer-lived
// "last good" copy (banksStaleTTL) that is served when the refresh fails — so a provider outage after
// the first success still shows the provider's real banks, not the static fallback.
const (
	banksTTL      = 24 * time.Hour
	banksStaleTTL = 7 * 24 * time.Hour
)

// ProviderBanks serves the ACTIVE payment provider's own bank list (GET /ref/banks, and the bank-code
// validation in resolve/add). The list is cached in Redis per provider, so switching the provider at
// runtime switches the list too. If the provider can't be reached (or doesn't support listing), it
// falls back to the static NIP list so the form never goes blank — the fallback is NOT cached.
type ProviderBanks struct {
	Provider Provider
	Redis    *goredis.Client // optional; nil ⇒ no caching
	Log      *slog.Logger
}

func (b ProviderBanks) List(ctx context.Context) []providers.Bank {
	log := logging.FromContext(ctx, b.Log)
	prov, err := b.Provider.Payment(ctx)
	if err != nil {
		log.Warn("payout banks: no active payment provider, using static list", "err", err.Error())
		return providers.StaticBanks()
	}
	freshKey := fmt.Sprintf("payout:banks:%s", prov.Name())
	staleKey := freshKey + ":stale"
	if cached := b.read(ctx, freshKey); cached != nil {
		return cached
	}
	list, err := prov.ListBanks(ctx, "NGN")
	if err != nil || len(list) == 0 {
		msg := "empty list"
		if err != nil {
			msg = err.Error()
		}
		if stale := b.read(ctx, staleKey); stale != nil {
			log.Warn("payout banks: provider refresh failed, serving last good list", "provider", prov.Name(), "err", msg)
			return stale
		}
		log.Warn("payout banks: provider list unavailable, using static list", "provider", prov.Name(), "err", msg)
		return providers.StaticBanks()
	}
	b.write(ctx, freshKey, list, banksTTL)
	b.write(ctx, staleKey, list, banksStaleTTL)
	return list
}

func (b ProviderBanks) read(ctx context.Context, key string) []providers.Bank {
	if b.Redis == nil {
		return nil
	}
	raw, err := b.Redis.Get(ctx, key).Bytes()
	if err != nil {
		return nil
	}
	var list []providers.Bank
	if json.Unmarshal(raw, &list) != nil || len(list) == 0 {
		return nil
	}
	return list
}

func (b ProviderBanks) write(ctx context.Context, key string, list []providers.Bank, ttl time.Duration) {
	if b.Redis == nil {
		return
	}
	if raw, err := json.Marshal(list); err == nil {
		b.Redis.Set(ctx, key, raw, ttl)
	}
}

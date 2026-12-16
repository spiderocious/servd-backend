//go:build integration

package configstore_test

import (
	"context"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/configstore"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

func TestConfigStore_ScopeResolution(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	store := configstore.New(h.Pool, h.Redis.Raw(), 30*time.Second)

	bizID := uuid.New()
	branchID := uuid.New()

	// global default
	if err := store.Set(ctx, configstore.ScopeGlobal, nil, "flag.auto_accept", false, nil); err != nil {
		t.Fatal(err)
	}
	if got := store.GetString(ctx, "flag.auto_accept", "unset", &bizID, &branchID); got != "false" && got != "unset" {
		// stored as bool, GetString won't coerce bool→string; use Decode instead
	}
	var g bool
	if !configstore.Decode(ctx, store, "flag.auto_accept", &bizID, &branchID, &g) || g != false {
		t.Fatalf("global resolve: want false, got %v", g)
	}

	// business override wins over global
	if err := store.Set(ctx, configstore.ScopeBusiness, &bizID, "flag.auto_accept", true, nil); err != nil {
		t.Fatal(err)
	}
	var b bool
	if !configstore.Decode(ctx, store, "flag.auto_accept", &bizID, &branchID, &b) || b != true {
		t.Fatalf("business override: want true, got %v", b)
	}

	// branch override wins over business
	if err := store.Set(ctx, configstore.ScopeBranch, &branchID, "flag.auto_accept", false, nil); err != nil {
		t.Fatal(err)
	}
	var br bool
	if !configstore.Decode(ctx, store, "flag.auto_accept", &bizID, &branchID, &br) || br != false {
		t.Fatalf("branch override: want false, got %v", br)
	}

	// a different business does NOT see the first's override — falls back to global (false)
	otherBiz := uuid.New()
	var o bool
	if !configstore.Decode(ctx, store, "flag.auto_accept", &otherBiz, nil, &o) || o != false {
		t.Fatalf("other business should fall back to global false, got %v", o)
	}
}

func TestConfigStore_CacheBustOnWrite(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	store := configstore.New(h.Pool, h.Redis.Raw(), 5*time.Minute)

	_ = store.Set(ctx, configstore.ScopeGlobal, nil, "k", "one", nil)
	if got := store.GetString(ctx, "k", "", nil, nil); got != "one" {
		t.Fatalf("want one, got %q", got)
	}
	// write again — a stale cache would still say "one"; a correct bust returns "two"
	_ = store.Set(ctx, configstore.ScopeGlobal, nil, "k", "two", nil)
	if got := store.GetString(ctx, "k", "", nil, nil); got != "two" {
		t.Fatalf("cache not busted on write: want two, got %q", got)
	}
}

// The registry reads provider selection from the config store (global scope). Proves the
// end-to-end "admin flips the active provider" path against a real store.
func TestRegistry_GlobalSelection(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	store := configstore.New(h.Pool, h.Redis.Raw(), 30*time.Second)
	reg := providers.NewRegistry(store)

	// two payment impls registered under different names
	mockP := providers.NewMockPayment(nil)
	reg.RegisterPayment("mock", mockP)
	reg.RegisterPayment("payshiga", mockP) // stand-in; same instance is fine for selection test

	// seed says mock (testinfra reseeds it); resolve → mock
	p, err := reg.Payment(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name() != "mock" {
		t.Fatalf("want mock active, got %q", p.Name())
	}

	// admin flips to payshiga (global)
	if err := store.Set(ctx, configstore.ScopeGlobal, nil, providers.KeyPayment, "payshiga", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Payment(ctx); err != nil {
		t.Fatalf("after flip: %v", err)
	}

	// flipping to an unregistered impl errors loudly
	if err := store.Set(ctx, configstore.ScopeGlobal, nil, providers.KeyPayment, "stripe", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Payment(ctx); err == nil {
		t.Fatalf("expected error for unregistered provider")
	}
}

// compile-time: ensure db package import stays used if the test file evolves.
var _ = db.New

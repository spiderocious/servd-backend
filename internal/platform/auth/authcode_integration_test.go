//go:build integration

// AuthCodeStore integration tests prove the cross-app login-handoff code store against a live Redis
// (via testinfra): the Issue → Consume round-trip, strict single-use via GETDEL (a second consume
// fails), and TTL expiry (a code is gone after its lifetime). The IP/audience bindings themselves are
// validated in the identity service; here we prove the store's storage contract end-to-end over the
// wire. Behind the `integration` tag.
package auth_test

import (
	"context"
	"testing"
	"time"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/testinfra"
)

func TestIntegration_AuthCode_IssueConsumeRoundTrip(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	store := auth.NewAuthCodeStore(h.Redis.Raw())

	want := auth.AuthCodePayload{
		UserID:      "user-1",
		BusinessID:  "biz-1",
		Audience:    "owner",
		IssuingIP:   "1.2.3.4",
		RedirectURI: "https://owner.getservd.io/auth/callback",
	}
	code, err := store.Issue(ctx, want)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if len(code) != 15 {
		t.Fatalf("code length = %d, want 15", len(code))
	}

	got, err := store.Consume(ctx, code)
	if err != nil {
		t.Fatalf("consume: %v", err)
	}
	if got.UserID != want.UserID || got.BusinessID != want.BusinessID ||
		got.Audience != want.Audience || got.IssuingIP != want.IssuingIP ||
		got.RedirectURI != want.RedirectURI {
		t.Fatalf("payload round-trip mismatch:\n got %+v\nwant %+v", got, want)
	}
	if got.CreatedAt.IsZero() {
		t.Fatalf("createdAt should be stamped at issue")
	}
}

func TestIntegration_AuthCode_SingleUse_GETDEL(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	store := auth.NewAuthCodeStore(h.Redis.Raw())

	code, err := store.Issue(ctx, auth.AuthCodePayload{UserID: "u", BusinessID: "b", Audience: "staff", IssuingIP: "9.9.9.9"})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if _, err := store.Consume(ctx, code); err != nil {
		t.Fatalf("first consume should succeed: %v", err)
	}
	// GETDEL deleted it atomically — a second consume (even a racing one) must fail.
	_, err = store.Consume(ctx, code)
	if err != auth.ErrAuthCodeInvalid {
		t.Fatalf("second consume should be ErrAuthCodeInvalid, got %v", err)
	}
}

func TestIntegration_AuthCode_TTLExpiry(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	// a 1s TTL so the test doesn't wait a full minute; proves the key really expires in Redis.
	store := auth.NewAuthCodeStore(h.Redis.Raw(), auth.WithAuthCodeTTL(1*time.Second))

	code, err := store.Issue(ctx, auth.AuthCodePayload{UserID: "u", BusinessID: "b", Audience: "owner", IssuingIP: "1.1.1.1"})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	_, err = store.Consume(ctx, code)
	if err != auth.ErrAuthCodeInvalid {
		t.Fatalf("expired code should be ErrAuthCodeInvalid, got %v", err)
	}
}

func TestIntegration_AuthCode_ConsumeMissing(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	store := auth.NewAuthCodeStore(h.Redis.Raw())

	_, err := store.Consume(ctx, "NEVERMINTEDCODE")
	if err != auth.ErrAuthCodeInvalid {
		t.Fatalf("missing code should be ErrAuthCodeInvalid, got %v", err)
	}
}

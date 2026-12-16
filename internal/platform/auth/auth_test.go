package auth

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestJWTRoundTrip(t *testing.T) {
	iss := NewIssuer("test-secret-abc", 15*time.Minute, 30*24*time.Hour)
	uid, biz := uuid.New(), uuid.New()
	tok, exp, err := iss.Mint(Claims{
		UserID: uid, BusinessID: biz, Perms: []string{PermEditMenus}, Audience: AudOwner, SessionID: "sid-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if time.Until(exp) <= 0 {
		t.Fatalf("exp in the past")
	}
	c, err := iss.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	if c.UserID != uid || c.BusinessID != biz || c.SessionID != "sid-1" {
		t.Fatalf("claims mismatch: %+v", c)
	}
	if !HasPerm(c.Perms, PermEditMenus) || HasPerm(c.Perms, PermIssueRefunds) {
		t.Fatalf("perms wrong: %v", c.Perms)
	}
}

func TestJWTRejectsWrongSecret(t *testing.T) {
	a := NewIssuer("secret-a", time.Minute, time.Hour)
	b := NewIssuer("secret-b", time.Minute, time.Hour)
	tok, _, _ := a.Mint(Claims{UserID: uuid.New(), BusinessID: uuid.New()})
	if _, err := b.Verify(tok); err == nil {
		t.Fatalf("expected verify to fail with wrong secret")
	}
}

func TestJWTRejectsExpired(t *testing.T) {
	// 1ms TTL, then wait past it. (NewIssuer clamps <=0 to the 15m default, so use a tiny positive.)
	iss := NewIssuer("s", 1*time.Millisecond, time.Hour)
	tok, _, _ := iss.Mint(Claims{UserID: uuid.New(), BusinessID: uuid.New()})
	time.Sleep(20 * time.Millisecond)
	if _, err := iss.Verify(tok); err == nil {
		t.Fatalf("expected expired token to fail verification")
	}
}

func TestArgon2idHashVerify(t *testing.T) {
	h, err := HashSecret("1234")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifySecret("1234", h) {
		t.Fatalf("correct secret should verify")
	}
	if VerifySecret("9999", h) {
		t.Fatalf("wrong secret must not verify")
	}
	// two hashes of the same secret differ (random salt)
	h2, _ := HashSecret("1234")
	if h == h2 {
		t.Fatalf("hashes should differ by salt")
	}
}

func TestRefreshTokenHashDeterministic(t *testing.T) {
	raw, hash := NewRefreshToken()
	if raw == "" || hash == "" {
		t.Fatal("empty token/hash")
	}
	if HashToken(raw) != hash {
		t.Fatalf("hash not deterministic for lookup")
	}
	raw2, hash2 := NewRefreshToken()
	if raw == raw2 || hash == hash2 {
		t.Fatalf("tokens should be unique")
	}
}

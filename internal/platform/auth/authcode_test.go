package auth

import (
	"strings"
	"testing"
	"time"
)

// genAuthCode must produce a 15-char code drawn only from the Crockford-base32 alphabet, and be
// overwhelmingly unique across draws (crypto/rand). We don't assert cryptographic quality here, only
// the format contract the RFC specifies + that we're not accidentally returning a constant.
func TestGenAuthCode_FormatAndUniqueness(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 2000; i++ {
		code, err := genAuthCode()
		if err != nil {
			t.Fatalf("genAuthCode: %v", err)
		}
		if len(code) != 15 {
			t.Fatalf("code length = %d, want 15 (%q)", len(code), code)
		}
		for _, r := range code {
			if !strings.ContainsRune(authCodeAlphabet, r) {
				t.Fatalf("code %q has char %q outside the alphabet", code, r)
			}
		}
		if seen[code] {
			t.Fatalf("duplicate code %q within 2000 draws — not crypto-random?", code)
		}
		seen[code] = true
	}
}

func TestAuthCodeAlphabet_ExcludesAmbiguous(t *testing.T) {
	if len(authCodeAlphabet) != 32 {
		t.Fatalf("alphabet should be 32 symbols, got %d", len(authCodeAlphabet))
	}
	for _, bad := range []rune{'I', 'L', 'O', 'U'} {
		if strings.ContainsRune(authCodeAlphabet, bad) {
			t.Fatalf("alphabet should exclude the ambiguous %q", bad)
		}
	}
}

// WithAuthCodeTTL overrides the default; a non-positive TTL is ignored (keeps the 60s default) so a
// mis-set env can never produce an immortal or already-dead code.
func TestNewAuthCodeStore_TTLOption(t *testing.T) {
	def := NewAuthCodeStore(nil)
	if def.ttl != 60*time.Second {
		t.Fatalf("default ttl = %v, want 60s", def.ttl)
	}
	custom := NewAuthCodeStore(nil, WithAuthCodeTTL(5*time.Second))
	if custom.ttl != 5*time.Second {
		t.Fatalf("custom ttl = %v, want 5s", custom.ttl)
	}
	ignored := NewAuthCodeStore(nil, WithAuthCodeTTL(-1))
	if ignored.ttl != 60*time.Second {
		t.Fatalf("non-positive ttl should be ignored, got %v", ignored.ttl)
	}
}

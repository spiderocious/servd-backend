package auth

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Auth-code store (sprint 011, cross-app login handoff): short opaque codes in Redis, 60-second TTL,
// strictly single-use. A code is minted on accounts. after a verified login and exchanged ONCE by the
// target app for the real token pair. The code never touches Postgres and is NEVER logged — it is a
// bearer credential for the 60 seconds it lives. Delivery (the redirect) is the FE's job; this only
// generates / stores / consumes.
type AuthCodeStore struct {
	rdb *goredis.Client
	ttl time.Duration
}

// AuthCodeOption customizes an AuthCodeStore at construction (keeps the common call — rdb only —
// unchanged).
type AuthCodeOption func(*AuthCodeStore)

// WithAuthCodeTTL overrides the default 60s lifetime. A non-positive value is ignored (keeps default),
// so a mis-set env can never produce an immortal or already-dead code.
func WithAuthCodeTTL(ttl time.Duration) AuthCodeOption {
	return func(s *AuthCodeStore) {
		if ttl > 0 {
			s.ttl = ttl
		}
	}
}

// NewAuthCodeStore builds the store with the RFC default TTL (60s — short, it's a handoff not a
// session).
func NewAuthCodeStore(rdb *goredis.Client, opts ...AuthCodeOption) *AuthCodeStore {
	s := &AuthCodeStore{rdb: rdb, ttl: 60 * time.Second}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// ErrAuthCodeInvalid is returned by Consume when the code does not exist (never minted, already used,
// or expired). The caller maps it to code_invalid_or_expired. A single error for all three is
// deliberate — the client must not be able to tell "wrong" from "expired" from "already used".
var ErrAuthCodeInvalid = errors.New("authcode: invalid or expired")

// AuthCodePayload is what a code is bound to at mint and validated against at exchange. All fields are
// server-derived — the client never supplies any of them. JSON-encoded as the Redis value.
type AuthCodePayload struct {
	UserID      string    `json:"userId"`
	BusinessID  string    `json:"businessId"`
	Audience    string    `json:"audience"`    // owner | staff | admin (resolved from the user's role kind)
	IssuingIP   string    `json:"issuingIp"`   // the client IP the code was minted for (IP-bind)
	RedirectURI string    `json:"redirectUri"` // the allow-listed URI the code was minted for
	CreatedAt   time.Time `json:"createdAt"`   // UTC
}

func authCodeKey(code string) string { return "authcode:" + code }

// Issue mints a fresh opaque code, stores the payload under it with the TTL, and returns the code.
// The code is 15 chars of crypto-random base32 (no structure the client can parse). Storage is
// SET … EX NX so the (astronomically unlikely) collision of two identical random codes can never
// clobber a live one — a collision simply retries.
func (s *AuthCodeStore) Issue(ctx context.Context, p AuthCodePayload) (string, error) {
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	val, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("authcode marshal: %w", err)
	}
	// Retry a handful of times on the vanishingly rare NX collision; give up rather than loop forever.
	for attempt := 0; attempt < 5; attempt++ {
		code, err := genAuthCode()
		if err != nil {
			return "", fmt.Errorf("authcode gen: %w", err)
		}
		ok, err := s.rdb.SetNX(ctx, authCodeKey(code), val, s.ttl).Result()
		if err != nil {
			return "", fmt.Errorf("authcode store: %w", err)
		}
		if ok {
			return code, nil
		}
	}
	return "", errors.New("authcode: could not mint a unique code")
}

// Consume atomically fetches and deletes a code (GETDEL), so it can be exchanged at most once even
// under a race — the losing racer sees ErrAuthCodeInvalid. A missing/expired code is the same error.
// Binding validation (IP, audience) is the caller's job on the returned payload; Consume only proves
// existence + single-use.
func (s *AuthCodeStore) Consume(ctx context.Context, code string) (AuthCodePayload, error) {
	raw, err := s.rdb.GetDel(ctx, authCodeKey(code)).Result()
	if errors.Is(err, goredis.Nil) {
		return AuthCodePayload{}, ErrAuthCodeInvalid
	}
	if err != nil {
		return AuthCodePayload{}, fmt.Errorf("authcode consume: %w", err)
	}
	var p AuthCodePayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		// A stored value that won't decode is corrupt — treat as invalid, don't 500 the exchange.
		return AuthCodePayload{}, ErrAuthCodeInvalid
	}
	return p, nil
}

// authCodeAlphabet is Crockford base32 (RFC §2 "base32/alphanumeric"): the 32 symbols that exclude
// I, L, O and U, so a code that ends up in front of a human (a log line, a support ticket) has no
// 1/I, 0/O or similar confusion. Exactly 32 symbols — a clean power of two keeps the draw unbiased.
const authCodeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// genAuthCode returns 15 characters drawn uniformly from the alphabet using crypto/rand (NOT
// math/rand — this is a security token). Each index is an unbiased draw in [0, len(alphabet)).
func genAuthCode() (string, error) {
	const n = 15
	b := make([]byte, n)
	for i := 0; i < n; i++ {
		idx, err := randIndex(len(authCodeAlphabet))
		if err != nil {
			return "", err
		}
		b[i] = authCodeAlphabet[idx]
	}
	return string(b), nil
}

// randIndex returns a uniform crypto-random integer in [0, max) via crypto/rand. max must be > 0.
func randIndex(max int) (int, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max)))
	if err != nil {
		return 0, err
	}
	return int(n.Int64()), nil
}

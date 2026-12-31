// Package auth holds the token + secret primitives (RFC §5): JWT access tokens, opaque refresh
// tokens, and Argon2id hashing for passwords/PINs. It knows nothing about users or HTTP — the
// identity module composes it. Access tokens are short-lived (15m) and carry a sid so a Redis
// denylist can switch on later (no revocation in v1, 1c.iv).
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"
)

// Claims are the access-token claims (RFC §5a.ii). Perms are the RBAC permission strings.
type Claims struct {
	UserID      uuid.UUID `json:"uid"`
	BusinessID  uuid.UUID `json:"biz"`
	RoleID      string    `json:"rid,omitempty"`
	Perms       []string  `json:"perms,omitempty"` // legacy: pre-Cosmos tokens; new tokens carry PermBits
	// PermBits is the permission set as a bitset over the catalogue code numbers (base64url); CatVer is the
	// catalogue version it was minted under (sprint 022). 417 permissions fit in ~70 characters.
	PermBits string `json:"pb,omitempty"`
	CatVer   int    `json:"pv,omitempty"`
	BranchScope string    `json:"branch,omitempty"` // "" = all branches
	Audience    string    `json:"aud"`              // "owner" | "staff" | "admin"
	SessionID   string    `json:"sid"`              // revocation hook
	jwt.RegisteredClaims
}

// TokenPair is an access + refresh token.
type TokenPair struct {
	Access       string    `json:"accessToken"`
	Refresh      string    `json:"refreshToken"`
	AccessExp    time.Time `json:"accessExpiresAt"`
	RefreshExp   time.Time `json:"refreshExpiresAt"`
}

// Issuer mints and verifies tokens with an HMAC secret. (RFC prefers asymmetric; HMAC is the v1
// implementation — swapping to EdDSA is a change HERE and nowhere else, since callers hold this
// type.)
type Issuer struct {
	secret     []byte
	accessTTL  time.Duration
	refreshTTL time.Duration
	issuer     string
}

// NewIssuer builds the token issuer.
func NewIssuer(secret string, accessTTL, refreshTTL time.Duration) *Issuer {
	if accessTTL <= 0 {
		accessTTL = 15 * time.Minute
	}
	if refreshTTL <= 0 {
		refreshTTL = 30 * 24 * time.Hour
	}
	return &Issuer{secret: []byte(secret), accessTTL: accessTTL, refreshTTL: refreshTTL, issuer: "servd"}
}

// AccessTTL / RefreshTTL expose the configured lifetimes.
func (i *Issuer) AccessTTL() time.Duration  { return i.accessTTL }
func (i *Issuer) RefreshTTL() time.Duration { return i.refreshTTL }

// Mint builds a signed access token for the claims, stamping exp/iat/sid.
func (i *Issuer) Mint(claims Claims) (string, time.Time, error) {
	now := time.Now()
	exp := now.Add(i.accessTTL)
	claims.RegisteredClaims = jwt.RegisteredClaims{
		Issuer:    i.issuer,
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(exp),
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	s, err := tok.SignedString(i.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("auth: sign: %w", err)
	}
	return s, exp, nil
}

// identityTokenTTL is the lifetime of the post-OTP identity token (sprint 021): long enough to list
// accesses and pick one, short enough to limit exposure. It carries no business/role claims.
const identityTokenTTL = 5 * time.Minute

// MintIdentity issues a short-lived token that names the PERSON (identity) but no business/role. Used in
// direct-mode login: /auth/accesses mints it after one OTP verify; /auth/authorize accepts it to mint a
// per-access handoff code. aud = AudIdentity; uid carries the identity id. Never valid on a business route.
func (i *Issuer) MintIdentity(identityID uuid.UUID) (string, time.Time, error) {
	now := time.Now()
	exp := now.Add(identityTokenTTL)
	claims := Claims{
		UserID:   identityID, // reuse the uid slot for the identity id (aud=identity distinguishes it)
		Audience: AudIdentity,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    i.issuer,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	s, err := tok.SignedString(i.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("auth: sign identity: %w", err)
	}
	return s, exp, nil
}

// IdentityTTL exposes the identity-token lifetime (for the expiresIn hint).
func (i *Issuer) IdentityTTL() time.Duration { return identityTokenTTL }

// Verify parses + validates an access token and returns its claims.
func (i *Issuer) Verify(token string) (*Claims, error) {
	var c Claims
	_, err := jwt.ParseWithClaims(token, &c, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method")
		}
		return i.secret, nil
	})
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// NewRefreshToken returns a new opaque refresh token (random) + its sha256 hash for storage.
// The raw token goes to the client; only the hash is stored (RFC §5b.ii).
func NewRefreshToken() (raw, hash string) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, HashToken(raw)
}

// HashToken is the storage hash for an opaque token (sha256, hex).
func HashToken(raw string) string {
	h := argonSalted([]byte(raw), fixedTokenSalt) // deterministic for lookup
	return hex.EncodeToString(h)
}

// --- Argon2id password/PIN hashing (RFC §5h) ---

const (
	argonTime    = 1
	argonMemory  = 64 * 1024
	argonThreads = 4
	argonKeyLen  = 32
	saltLen      = 16
)

// fixedTokenSalt makes refresh-token hashing deterministic (needed for DB lookup by hash). A
// refresh token is already 256 bits of entropy, so a per-token random salt (which we couldn't
// look up by) is unnecessary; a fixed salt + argon2 is a sound keyed hash here.
var fixedTokenSalt = []byte("servd-refresh-token-v1")

func argonSalted(password, salt []byte) []byte {
	return argon2.IDKey(password, salt, argonTime, argonMemory, argonThreads, argonKeyLen)
}

// HashSecret hashes a password/PIN with a random salt; returns an encoded string safe to store.
func HashSecret(secret string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argonSalted([]byte(secret), salt)
	return fmt.Sprintf("argon2id$%s$%s",
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// VerifySecret checks a password/PIN against an encoded hash, constant-time (RFC §5h).
func VerifySecret(secret, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 3 || parts[0] != "argon2id" {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[1])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil {
		return false
	}
	got := argonSalted([]byte(secret), salt)
	return subtle.ConstantTimeCompare(got, want) == 1
}

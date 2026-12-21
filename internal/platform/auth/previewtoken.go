package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Menu-preview tokens: a signed, self-contained, READ-ONLY capability that lets the guest app render a
// business's menus (live, scheduled or still draft) for the owner to look at — without the owner's
// session, which doesn't exist on the guest origin. It authorises nothing but reading the preview
// payload (no ordering, no calls, no writes). Stateless: HMAC-SHA256 over the payload, keyed from the
// JWT secret with a purpose prefix so a preview token can never be replayed as (or forged into) any
// other credential. There is no revocation in v1 (consistent with the JWT decision); the TTL bounds it.

// ErrBadPreviewToken is returned for a malformed, forged or expired preview token.
var ErrBadPreviewToken = errors.New("auth: invalid preview token")

// PreviewClaims is what a preview token carries.
type PreviewClaims struct {
	BusinessID uuid.UUID  `json:"b"`
	GroupID    *uuid.UUID `json:"g,omitempty"` // nil ⇒ every menu of the business
	ExpiresAt  int64      `json:"exp"`         // unix seconds
}

const previewPrefix = "pv1"

func previewKey(secret string) []byte {
	k := sha256.Sum256([]byte("servd-menu-preview|" + secret))
	return k[:]
}

func previewSig(secret, payload string) string {
	m := hmac.New(sha256.New, previewKey(secret))
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// SignPreview mints a preview token valid until `until`.
func SignPreview(secret string, c PreviewClaims, until time.Time) string {
	c.ExpiresAt = until.Unix()
	raw, _ := json.Marshal(c) // a plain struct of uuids/ints: cannot fail
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return previewPrefix + "." + payload + "." + previewSig(secret, payload)
}

// ParsePreview verifies the signature (constant-time) and expiry and returns the claims.
func ParsePreview(secret, token string, now time.Time) (PreviewClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != previewPrefix {
		return PreviewClaims{}, ErrBadPreviewToken
	}
	if !hmac.Equal([]byte(previewSig(secret, parts[1])), []byte(parts[2])) {
		return PreviewClaims{}, ErrBadPreviewToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return PreviewClaims{}, ErrBadPreviewToken
	}
	var c PreviewClaims
	if err := json.Unmarshal(raw, &c); err != nil || c.BusinessID == uuid.Nil {
		return PreviewClaims{}, ErrBadPreviewToken
	}
	if now.Unix() >= c.ExpiresAt {
		return PreviewClaims{}, ErrBadPreviewToken
	}
	return c, nil
}

// Package pinref is the one place a payout PIN is ever handled at the HTTP edge. A client sends the PIN ONCE, to a
// verify route, and gets back a short-lived, single-use, purpose-bound *reference*. Every protected route then takes
// that reference (header X-Pin-Ref) through one guard — handlers and services never see a PIN. All wrong-PIN
// guessing is confined to the verify route, which carries the lockout (5 wrong tries / 15 minutes).
package pinref

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	goredis "github.com/redis/go-redis/v9"
)

// Header carries the reference on protected requests.
const Header = "X-Pin-Ref"

// Purposes a reference can be minted for. A reference for one purpose is rejected for any other.
const (
	PurposeRequest        = "payout.request"
	PurposeApprove        = "payout.approve"
	PurposeAutoSettings   = "payout.auto-settings"
	PurposeDefaultAccount = "payout.default-account"
	PurposePinChange      = "payout.pin-change"
)

// ValidPurpose reports whether p is one of the known purposes.
func ValidPurpose(p string) bool {
	switch p {
	case PurposeRequest, PurposeApprove, PurposeAutoSettings, PurposeDefaultAccount, PurposePinChange:
		return true
	}
	return false
}

var (
	CodeRequired = codes.New("SV-PIN-ERR-0001", "pin.required", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeInvalid  = codes.New("SV-PIN-ERR-0002", "pin.ref_invalid", codes.SevForbidden, http.StatusForbidden)
	CodeLocked   = codes.New("SV-PIN-ERR-0003", "pin.locked", codes.SevRateLimited, http.StatusTooManyRequests)
	CodeNotSet   = codes.New("SV-PIN-ERR-0004", "pin.not_set", codes.SevConflict, http.StatusConflict)
)

func init() {
	for k, v := range map[string]string{
		"pin.required":    "Enter your payout PIN to continue.",
		"pin.ref_invalid": "Your PIN check expired. Enter your PIN again.",
		"pin.locked":      "Too many wrong PIN attempts. Try again later.",
		"pin.not_set":     "Set a payout PIN first.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

// RequiredMessageKeys are the registry keys this package needs at boot.
func RequiredMessageKeys() []string {
	return []string{"pin.required", "pin.ref_invalid", "pin.locked", "pin.not_set"}
}

// Scope is what a reference is bound to. Consume only succeeds for the same scope.
type Scope struct {
	BusinessID string `json:"b"`
	UserID     string `json:"u"`
	SessionID  string `json:"s"`
	Purpose    string `json:"p"`
}

// KV is the tiny key-value surface the Store needs (Redis in prod, an in-memory fake in tests).
type KV interface {
	Set(ctx context.Context, key, val string, ttl time.Duration) error
	GetDel(ctx context.Context, key string) (string, bool, error)
	// Incr increments a counter, setting ttl on first creation; returns the new value and remaining ttl.
	Incr(ctx context.Context, key string, ttl time.Duration) (int64, time.Duration, error)
	TTLOf(ctx context.Context, key string) (int64, time.Duration, error) // current counter (0 if absent) + ttl
	Del(ctx context.Context, key string) error
}

// Store issues and consumes references and tracks failed attempts.
type Store struct {
	kv       KV
	TTL      time.Duration // reference lifetime
	MaxFails int           // wrong PINs allowed per Window
	Window   time.Duration
}

// New builds a Redis-backed Store with the product defaults: 3-minute references, 5 wrong tries / 15 minutes.
func New(rdb *goredis.Client) *Store {
	return NewWithKV(redisKV{rdb}, 3*time.Minute, 5, 15*time.Minute)
}

// NewWithKV is the injectable constructor (tests).
func NewWithKV(kv KV, ttl time.Duration, maxFails int, window time.Duration) *Store {
	return &Store{kv: kv, TTL: ttl, MaxFails: maxFails, Window: window}
}

var ErrInvalid = errors.New("pinref: invalid or expired reference")

func refKey(ref string) string {
	h := sha256.Sum256([]byte(ref))
	return "pinref:ref:" + hex.EncodeToString(h[:])
}

func failKey(biz, user string) string { return "pinref:fail:" + biz + ":" + user }

// Issue mints a reference for the scope. Only a hash of the reference is stored.
func (s *Store) Issue(ctx context.Context, sc Scope) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	ref := base64.RawURLEncoding.EncodeToString(b)
	raw, _ := json.Marshal(sc)
	if err := s.kv.Set(ctx, refKey(ref), string(raw), s.TTL); err != nil {
		return "", err
	}
	return ref, nil
}

// Consume validates and burns the reference (single use). It fails for an unknown/expired/used reference or a
// scope mismatch (wrong business, user, session or purpose) — and a mismatch also burns it.
func (s *Store) Consume(ctx context.Context, ref string, want Scope) error {
	if ref == "" {
		return ErrInvalid
	}
	raw, ok, err := s.kv.GetDel(ctx, refKey(ref))
	if err != nil {
		return err
	}
	if !ok {
		return ErrInvalid
	}
	var got Scope
	if json.Unmarshal([]byte(raw), &got) != nil || got != want {
		return ErrInvalid
	}
	return nil
}

// Locked reports whether this user is locked out of the verify route, and for how long.
func (s *Store) Locked(ctx context.Context, biz, user string) (bool, time.Duration, error) {
	n, ttl, err := s.kv.TTLOf(ctx, failKey(biz, user))
	if err != nil {
		return false, 0, err
	}
	return n >= int64(s.MaxFails), ttl, nil
}

// Fail records a wrong PIN and reports whether that attempt locked the user out.
func (s *Store) Fail(ctx context.Context, biz, user string) (bool, time.Duration, error) {
	n, ttl, err := s.kv.Incr(ctx, failKey(biz, user), s.Window)
	if err != nil {
		return false, 0, err
	}
	return n >= int64(s.MaxFails), ttl, nil
}

// Reset clears the failure counter after a correct PIN.
func (s *Store) Reset(ctx context.Context, biz, user string) error {
	return s.kv.Del(ctx, failKey(biz, user))
}

// ---- Guard ----

// GuardDeps wires the route guard.
type GuardDeps struct {
	Store *Store
	// HasPin reports whether the business has a payout PIN. With no PIN the guard lets the request through.
	HasPin func(ctx context.Context, businessID string) (bool, error)
	// Principal returns the caller's business, user and session ids (ok=false → unauthenticated).
	Principal func(c *gin.Context) (businessID, userID, sessionID string, ok bool)
	RU        *httpx.ResponseUtil
}

// Require returns middleware that demands a valid, unused reference for `purpose` in the X-Pin-Ref header whenever
// the business has a PIN. The reference is consumed. Mount it AFTER the auth middleware.
func (g GuardDeps) Require(purpose string) gin.HandlerFunc {
	return func(c *gin.Context) {
		biz, user, sid, ok := g.Principal(c)
		if !ok {
			g.RU.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		has, err := g.HasPin(c.Request.Context(), biz)
		if err != nil {
			g.RU.Fail(c, httpx.NewFailure(codes.ServerFault).WithDiagnostic("pin gate: "+err.Error()))
			c.Abort()
			return
		}
		if !has {
			c.Next()
			return
		}
		ref := c.GetHeader(Header)
		if ref == "" {
			g.RU.Fail(c, httpx.NewFailure(CodeRequired))
			c.Abort()
			return
		}
		if err := g.Store.Consume(c.Request.Context(), ref, Scope{BusinessID: biz, UserID: user, SessionID: sid, Purpose: purpose}); err != nil {
			g.RU.Fail(c, httpx.NewFailure(CodeInvalid))
			c.Abort()
			return
		}
		c.Next()
	}
}

// ---- Redis adapter ----

type redisKV struct{ r *goredis.Client }

func (k redisKV) Set(ctx context.Context, key, val string, ttl time.Duration) error {
	return k.r.Set(ctx, key, val, ttl).Err()
}

func (k redisKV) GetDel(ctx context.Context, key string) (string, bool, error) {
	v, err := k.r.GetDel(ctx, key).Result()
	if errors.Is(err, goredis.Nil) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (k redisKV) Incr(ctx context.Context, key string, ttl time.Duration) (int64, time.Duration, error) {
	n, err := k.r.Incr(ctx, key).Result()
	if err != nil {
		return 0, 0, err
	}
	if n == 1 {
		k.r.Expire(ctx, key, ttl)
	}
	d, _ := k.r.TTL(ctx, key).Result()
	return n, d, nil
}

func (k redisKV) TTLOf(ctx context.Context, key string) (int64, time.Duration, error) {
	v, err := k.r.Get(ctx, key).Int64()
	if errors.Is(err, goredis.Nil) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	d, _ := k.r.TTL(ctx, key).Result()
	return v, d, nil
}

func (k redisKV) Del(ctx context.Context, key string) error { return k.r.Del(ctx, key).Err() }

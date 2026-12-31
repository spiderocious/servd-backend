package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// OTP store (RFC §5c): 6-digit codes in Redis, 10-min TTL, 30-s resend cooldown, attempt-capped,
// single-use. The code never touches Postgres. Delivery is via the mockable OtpSender; this only
// generates/stores/verifies.
type OTPStore struct {
	rdb      *goredis.Client
	ttl      time.Duration
	resend   time.Duration
	maxTries int
	// fixedCode, when non-empty, is issued instead of a random 6-digit code. It makes every challenge
	// the SAME predictable code so a contributor or QA can log in without a real mail/SMS provider.
	// It is a deliberate backdoor: the composition root (server.go) sets it whenever USE_DEFAULT_OTP
	// asks for it, in any environment (production included). Empty = always random — the default.
	fixedCode string
}

// Option customizes an OTPStore at construction. Keeps the common call (rdb only) unchanged.
type Option func(*OTPStore)

// WithFixedCode makes Issue return this exact code every time, instead of a random one. Intended
// only for dev (see OTPStore.fixedCode). A code that isn't exactly 6 digits is ignored (random).
func WithFixedCode(code string) Option {
	return func(s *OTPStore) {
		if isSixDigits(code) {
			s.fixedCode = code
		}
	}
}

// NewOTPStore builds the store with the RFC defaults.
func NewOTPStore(rdb *goredis.Client, opts ...Option) *OTPStore {
	s := &OTPStore{rdb: rdb, ttl: 10 * time.Minute, resend: 30 * time.Second, maxTries: 5}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

var (
	ErrResendTooSoon = errors.New("otp: resend too soon")
	ErrNoChallenge   = errors.New("otp: no active challenge")
	ErrWrongCode     = errors.New("otp: wrong code")
	ErrTooManyTries  = errors.New("otp: too many attempts")
)

func codeKey(id string) string   { return "otp:code:" + id }
func resendKey(id string) string { return "otp:resend:" + id }
func triesKey(id string) string  { return "otp:tries:" + id }

// Issue generates a code for an identifier (e.g. an email/phone), enforcing the resend cooldown.
// Returns the code so the caller can hand it to the OtpSender. The resend window is set on issue.
func (s *OTPStore) Issue(ctx context.Context, id string) (string, error) {
	if ttl, _ := s.rdb.TTL(ctx, resendKey(id)).Result(); ttl > 0 {
		return "", ErrResendTooSoon
	}
	code := s.fixedCode
	if code == "" {
		code = gen6()
	}
	pipe := s.rdb.TxPipeline()
	pipe.Set(ctx, codeKey(id), code, s.ttl)
	pipe.Set(ctx, resendKey(id), "1", s.resend)
	pipe.Del(ctx, triesKey(id))
	if _, err := pipe.Exec(ctx); err != nil {
		return "", fmt.Errorf("otp issue: %w", err)
	}
	return code, nil
}

// Verify checks a submitted code, consuming it on success and capping attempts.
func (s *OTPStore) Verify(ctx context.Context, id, code string) error {
	want, err := s.rdb.Get(ctx, codeKey(id)).Result()
	if errors.Is(err, goredis.Nil) {
		return ErrNoChallenge
	}
	if err != nil {
		return fmt.Errorf("otp verify: %w", err)
	}
	tries, _ := s.rdb.Incr(ctx, triesKey(id)).Result()
	s.rdb.Expire(ctx, triesKey(id), s.ttl)
	if int(tries) > s.maxTries {
		s.rdb.Del(ctx, codeKey(id))
		return ErrTooManyTries
	}
	if code != want {
		return ErrWrongCode
	}
	// single-use: consume
	s.rdb.Del(ctx, codeKey(id), triesKey(id))
	return nil
}

// Reinstate puts a just-consumed code back for the rest of its life. It is used when the code was valid but
// the sign-in was refused for a reason that is not the person's fault (a paused membership): the person has
// learned why, and once re-enabled they can use the same code or ask for a new one without the cooldown.
func (s *OTPStore) Reinstate(ctx context.Context, id, code string) error {
	if !isSixDigits(code) {
		return nil // nothing was verified on this path (e.g. an identity token carried the sign-in)
	}
	pipe := s.rdb.TxPipeline()
	pipe.Set(ctx, codeKey(id), code, s.ttl)
	pipe.Del(ctx, resendKey(id), triesKey(id))
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("otp reinstate: %w", err)
	}
	return nil
}

func gen6() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(1000000))
	return fmt.Sprintf("%06d", n.Int64())
}

// isSixDigits reports whether s is exactly six ASCII digits (a valid OTP shape).
func isSixDigits(s string) bool {
	if len(s) != 6 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Peek returns the currently-live code for id WITHOUT consuming it or touching the attempt counter.
// It exists for the async delivery worker (which sends the code the API issued); it is never exposed
// to a request path. ErrNoChallenge when the code expired or was already consumed.
func (s *OTPStore) Peek(ctx context.Context, id string) (string, error) {
	code, err := s.rdb.Get(ctx, codeKey(id)).Result()
	if errors.Is(err, goredis.Nil) {
		return "", ErrNoChallenge
	}
	if err != nil {
		return "", fmt.Errorf("otp peek: %w", err)
	}
	return code, nil
}

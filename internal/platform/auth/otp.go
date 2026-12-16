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
	rdb     *goredis.Client
	ttl     time.Duration
	resend  time.Duration
	maxTries int
}

// NewOTPStore builds the store with the RFC defaults.
func NewOTPStore(rdb *goredis.Client) *OTPStore {
	return &OTPStore{rdb: rdb, ttl: 10 * time.Minute, resend: 30 * time.Second, maxTries: 5}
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
	code := gen6()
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

func gen6() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(1000000))
	return fmt.Sprintf("%06d", n.Int64())
}

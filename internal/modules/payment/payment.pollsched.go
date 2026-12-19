package payment

import (
	"context"
	"strconv"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// redisPollScheduler is the poll-first backoff schedule (PollScheduler) backed by Redis, used by the
// on-demand "I've paid" verify to tell the worker when to re-check a pending payment.
//
// Model: one sorted set `pollsched:z` whose members are payment refs, scored by the next-due unix
// time; one hash-free attempt counter per ref at `pollsched:a:<ref>` (with a TTL so it self-expires).
// Arm advances a ref to the next backoff step; Due pops refs whose time has arrived and re-arms them;
// Clear drops a ref. A ref that has reached the max attempts is NOT re-armed by Due — it is dropped,
// returning the UX to the "I've paid?" state until the user taps again (which calls Arm afresh).
type redisPollScheduler struct {
	rdb *goredis.Client
}

// NewRedisPollScheduler builds the scheduler. nil rdb yields a nil scheduler (the service treats a
// nil PollScheduler as "no background poll", still verifying on demand and via the DB backstop).
func NewRedisPollScheduler(rdb *goredis.Client) PollScheduler {
	if rdb == nil {
		return nil
	}
	return &redisPollScheduler{rdb: rdb}
}

const (
	pollSchedZKey = "pollsched:z"
	pollAttrKey   = "pollsched:a:"
	// backoff steps (seconds) the poll widens through; after the last, the schedule expires.
	pollMaxAttempts = 7
	pollAttrTTL     = 30 * time.Minute // counter self-expires well after the schedule would end
)

// backoffFor returns the delay before poll attempt n (0-indexed): 5, 10, 20, 40, 60, 120, 180s.
func backoffFor(attempt int) time.Duration {
	steps := []int{5, 10, 20, 40, 60, 120, 180}
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(steps) {
		attempt = len(steps) - 1
	}
	return time.Duration(steps[attempt]) * time.Second
}

// Arm (re)starts or advances a ref's poll schedule: increment its attempt counter and set its
// next-due to now + backoff(attempt). Arming a ref past the max attempts drops it instead (the
// schedule has run its course; the UI falls back to "I've paid?").
func (s *redisPollScheduler) Arm(ctx context.Context, ref string) error {
	attempt, err := s.rdb.Incr(ctx, pollAttrKey+ref).Result()
	if err != nil {
		return err
	}
	_ = s.rdb.Expire(ctx, pollAttrKey+ref, pollAttrTTL).Err()
	if int(attempt) > pollMaxAttempts {
		return s.Clear(ctx, ref)
	}
	due := time.Now().Add(backoffFor(int(attempt) - 1)).Unix()
	return s.rdb.ZAdd(ctx, pollSchedZKey, goredis.Z{Score: float64(due), Member: ref}).Err()
}

// Due returns up to limit refs whose next-due time has arrived, re-arming each (advancing to its
// next backoff step) so the worker keeps polling until the ref settles (Clear) or its schedule
// expires. Refs are removed from the due window as they're returned so a concurrent Due won't
// double-issue them within the same tick.
func (s *redisPollScheduler) Due(ctx context.Context, limit int) ([]string, error) {
	now := strconv.FormatInt(time.Now().Unix(), 10)
	refs, err := s.rdb.ZRangeByScore(ctx, pollSchedZKey, &goredis.ZRangeBy{
		Min: "-inf", Max: now, Count: int64(limit),
	}).Result()
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		// Re-arm first (advance the schedule) so a slow reconcile doesn't lose the ref; a successful
		// reconcile will Clear it, and an expired schedule drops it inside Arm.
		if err := s.Arm(ctx, ref); err != nil {
			// if re-arm failed, at least remove it from the current due window to avoid a hot loop.
			_ = s.rdb.ZRem(ctx, pollSchedZKey, ref).Err()
		}
	}
	return refs, nil
}

// Clear drops a ref's schedule entirely — called when the payment settles (success/failure).
func (s *redisPollScheduler) Clear(ctx context.Context, ref string) error {
	if err := s.rdb.ZRem(ctx, pollSchedZKey, ref).Err(); err != nil {
		return err
	}
	return s.rdb.Del(ctx, pollAttrKey+ref).Err()
}

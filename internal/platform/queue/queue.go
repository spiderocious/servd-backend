// Package queue is a minimal Redis-list work queue (sprint-008 RFC-002 §3e). The platform drains the
// Postgres outbox for events; this is a separate, lightweight "work signal" for async jobs the worker
// should pick up — today only AI-Snap extraction. Push LPUSHes a JSON payload; Pop BRPOPs it
// (blocking, ctx-cancellable), so producer and consumer are decoupled and the worker sleeps until
// there is work.
//
// Durability: a Redis list is at-least-once-ish but NOT crash-proof mid-processing — a job popped by a
// worker that then dies is lost from the queue. That is acceptable for v1: the job's own record (in
// Mongo for AI-Snap) is the source of truth for status, so a lost signal surfaces as a job stuck in
// its pre-processing state that the owner can re-run. A follow-up can add a processing-set + reclaim,
// or move to outbox-driven dispatch, without changing this seam.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Queue is one named Redis-list queue.
type Queue struct {
	rdb *goredis.Client
	key string
}

// New binds a queue to a Redis key (e.g. "queue:aisnap").
func New(rdb *goredis.Client, key string) *Queue { return &Queue{rdb: rdb, key: key} }

// Push appends a JSON-encoded payload to the queue (LPUSH). Producer side (the API request path).
func (q *Queue) Push(ctx context.Context, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return q.rdb.LPush(ctx, q.key, b).Err()
}

// Pop blocks up to timeout for the next payload (BRPOP from the tail — FIFO with LPUSH). Returns
// (bytes, true, nil) on a job, (nil, false, nil) on timeout with nothing available (so the worker can
// re-check ctx and loop), or (nil, false, err) on a real Redis error. A cancelled ctx surfaces as the
// ctx error. timeout ≤ 0 is treated as a 1s poll so a caller can't accidentally block forever and
// miss ctx cancellation between pops.
func (q *Queue) Pop(ctx context.Context, timeout time.Duration) ([]byte, bool, error) {
	if timeout <= 0 {
		timeout = time.Second
	}
	res, err := q.rdb.BRPop(ctx, timeout, q.key).Result()
	if err != nil {
		if errors.Is(err, goredis.Nil) {
			return nil, false, nil // BRPOP timed out with no element — normal idle
		}
		return nil, false, err
	}
	// BRPOP returns [key, value]; the value is the second element.
	if len(res) != 2 {
		return nil, false, nil
	}
	return []byte(res[1]), true, nil
}

// Depth reports how many items are waiting (LLEN) — for a queue-depth gauge so a stuck worker is
// visible, mirroring the outbox-lag gauge.
func (q *Queue) Depth(ctx context.Context) (int64, error) {
	return q.rdb.LLen(ctx, q.key).Result()
}

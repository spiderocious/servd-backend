//go:build integration

// Queue integration tests prove the Redis-list work queue against a live Redis (via testinfra): FIFO
// push/pop, blocking-pop timeout on an empty queue, and depth. Behind the `integration` tag.
package queue

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"servd/backend/internal/platform/testinfra"
)

type payload struct {
	JobID string `json:"jobId"`
	N     int    `json:"n"`
}

func TestIntegration_Queue_PushPopFIFO(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	q := New(h.Redis.Raw(), "queue:test:fifo")

	for i := 1; i <= 3; i++ {
		if err := q.Push(ctx, payload{JobID: "j", N: i}); err != nil {
			t.Fatalf("push %d: %v", i, err)
		}
	}
	if d, _ := q.Depth(ctx); d != 3 {
		t.Fatalf("depth = %d, want 3", d)
	}
	// LPUSH + BRPOP ⇒ FIFO: items come out in the order they went in.
	for i := 1; i <= 3; i++ {
		raw, ok, err := q.Pop(ctx, time.Second)
		if err != nil || !ok {
			t.Fatalf("pop %d: ok=%v err=%v", i, ok, err)
		}
		var p payload
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if p.N != i {
			t.Fatalf("FIFO violated: got %d, want %d", p.N, i)
		}
	}
	if d, _ := q.Depth(ctx); d != 0 {
		t.Fatalf("depth after drain = %d, want 0", d)
	}
}

func TestIntegration_Queue_PopEmptyTimesOut(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	q := New(h.Redis.Raw(), "queue:test:empty")

	start := time.Now()
	raw, ok, err := q.Pop(ctx, 1) // 1s block
	if err != nil {
		t.Fatalf("pop empty returned err: %v", err)
	}
	if ok || raw != nil {
		t.Fatalf("empty queue should yield (nil,false), got ok=%v", ok)
	}
	if time.Since(start) < 500*time.Millisecond {
		t.Fatalf("BRPOP should have blocked ~1s, returned too fast")
	}
}

func TestIntegration_Queue_PopCancelledCtx(t *testing.T) {
	h := testinfra.New(t)
	q := New(h.Redis.Raw(), "queue:test:cancel")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := q.Pop(ctx, 5*time.Second); err == nil {
		t.Fatal("a cancelled ctx should surface as an error, not block")
	}
}

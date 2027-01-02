// Package sse is the Server-Sent Events hub (RFC §8). Realtime is server→client ONLY; client
// actions stay REST. Fan-out is via Redis pub/sub so any api instance can deliver an event
// published by any other (or by the worker). Each client subscribes to channels for its scope
// (business/branch/surface or a guest's order). Heartbeats keep the connection alive; a
// reconnecting client may replay missed events via Last-Event-ID against a short Redis backlog.
package sse

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"servd/backend/internal/platform/logging"

	"github.com/gin-gonic/gin"
	goredis "github.com/redis/go-redis/v9"
)

// Message is one event delivered to subscribers of a channel.
type Message struct {
	ID    string          `json:"id"`    // monotonic-ish id for Last-Event-ID (we use a Redis stream-ish seq)
	Event string          `json:"event"` // the event name, e.g. "order.created"
	Data  json.RawMessage `json:"data"`
}

// Hub publishes to and subscribes from Redis pub/sub channels.
type Hub struct {
	rdb        *goredis.Client
	log        *slog.Logger
	backlogTTL time.Duration
	backlogLen int64
}

// NewHub builds the hub.
func NewHub(rdb *goredis.Client, log *slog.Logger) *Hub {
	return &Hub{rdb: rdb, log: log, backlogTTL: 5 * time.Minute, backlogLen: 100}
}

// channel is the Redis pub/sub channel name for a scope key.
func channel(scopeKey string) string { return "sse:" + scopeKey }
func backlog(scopeKey string) string { return "sse:backlog:" + scopeKey }

// Publish fans an event out to all subscribers of a scope key and appends it to that key's short
// backlog (for Last-Event-ID replay). Called by the SSE Dispatcher (from the outbox worker).
func (h *Hub) Publish(ctx context.Context, scopeKey, event string, data json.RawMessage) error {
	// append to the backlog stream and get its id
	id, err := h.rdb.XAdd(ctx, &goredis.XAddArgs{
		Stream: backlog(scopeKey),
		MaxLen: h.backlogLen,
		Approx: true,
		Values: map[string]any{"event": event, "data": string(data)},
	}).Result()
	if err != nil {
		// backlog is best-effort; still publish live
		id = strconv.FormatInt(time.Now().UnixNano(), 10)
	} else {
		_ = h.rdb.Expire(ctx, backlog(scopeKey), h.backlogTTL).Err()
	}
	msg := Message{ID: id, Event: event, Data: data}
	b, _ := json.Marshal(msg)
	if err := h.rdb.Publish(ctx, channel(scopeKey), b).Err(); err != nil {
		return fmt.Errorf("sse publish: %w", err)
	}
	return nil
}

// Stream handles an SSE HTTP connection for the given scope keys. It replays any backlog after
// Last-Event-ID, then streams live messages until the client disconnects or ctx is cancelled.
func (h *Hub) Stream(c *gin.Context, scopeKeys ...string) { h.StreamFiltered(c, nil, scopeKeys...) }

// StreamFiltered is Stream where allow decides, per event name, whether this subscriber may receive it
// (sprint 022: one stream, but each family of events needs its own realtime permission). nil allows all.
func (h *Hub) StreamFiltered(c *gin.Context, allow func(event string) bool, scopeKeys ...string) {
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no") // disable proxy buffering
	// The server's WriteTimeout (15 s) applies to the whole response and would cut every stream at its first
	// heartbeat (QA CA: streams died at ~20 s with UND_ERR_SOCKET). A stream is long-lived by design, so clear
	// the write deadline for this connection only; the request context still ends it when the client leaves.
	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{})
	c.Writer.Flush()

	ctx := c.Request.Context()
	log := logging.FromContext(ctx, h.log)

	// subscribe to all scope channels
	chans := make([]string, len(scopeKeys))
	for i, k := range scopeKeys {
		chans[i] = channel(k)
	}
	sub := h.rdb.Subscribe(ctx, chans...)
	defer func() { _ = sub.Close() }()
	ch := sub.Channel()

	// replay backlog after Last-Event-ID (best-effort)
	if lastID := c.GetHeader("Last-Event-ID"); lastID != "" {
		for _, k := range scopeKeys {
			h.replay(ctx, c.Writer, k, lastID, allow)
		}
	}

	// initial comment so the client's onopen fires immediately
	_, _ = io.WriteString(c.Writer, ": connected\n\n")
	c.Writer.Flush()

	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if _, err := io.WriteString(c.Writer, ": ping\n\n"); err != nil {
				return
			}
			c.Writer.Flush()
		case m, ok := <-ch:
			if !ok {
				return
			}
			var msg Message
			if err := json.Unmarshal([]byte(m.Payload), &msg); err != nil {
				log.Warn("sse bad payload", "err", err.Error())
				continue
			}
			if allow != nil && !allow(msg.Event) {
				continue
			}
			writeEvent(c.Writer, msg)
			c.Writer.Flush()
		}
	}
}

func (h *Hub) replay(ctx context.Context, w io.Writer, scopeKey, lastID string, allow func(string) bool) {
	// XRANGE after the last id (exclusive)
	msgs, err := h.rdb.XRangeN(ctx, backlog(scopeKey), "("+lastID, "+", h.backlogLen).Result()
	if err != nil {
		return
	}
	for _, x := range msgs {
		event, _ := x.Values["event"].(string)
		if allow != nil && !allow(event) {
			continue
		}
		data, _ := x.Values["data"].(string)
		writeEvent(w, Message{ID: x.ID, Event: event, Data: json.RawMessage(data)})
	}
}

func writeEvent(w io.Writer, m Message) {
	if m.ID != "" {
		_, _ = io.WriteString(w, "id: "+m.ID+"\n")
	}
	if m.Event != "" {
		_, _ = io.WriteString(w, "event: "+m.Event+"\n")
	}
	_, _ = io.WriteString(w, "data: "+string(m.Data)+"\n\n")
}

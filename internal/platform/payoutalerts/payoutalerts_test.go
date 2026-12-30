package payoutalerts

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"servd/backend/internal/platform/outbox"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type captureEmailer struct{ sent []providers.Email }

func (c *captureEmailer) SendEmail(_ context.Context, m providers.Email) error {
	c.sent = append(c.sent, m)
	return nil
}
func (c *captureEmailer) Name() string { return "capture" }

type resolver struct{ e providers.Emailer }

func (r resolver) Email(context.Context) (providers.Emailer, error) { return r.e, nil }

type nextSpy struct{ n int }

func (s *nextSpy) Dispatch(context.Context, outbox.Event) error { s.n++; return nil }

func TestDescribe_CoversLifecycleEvents(t *testing.T) {
	for _, kind := range []string{"payout.payout.requested", "payout.payout.approved", "payout.payout.completed", "payout.payout.failed"} {
		subj, body, ok := describe(kind, "₦1,000.00", "the bank was unavailable")
		if !ok || subj == "" || body == "" {
			t.Fatalf("%s should produce an email", kind)
		}
	}
	if _, _, ok := describe("order.order.created", "x", ""); ok {
		t.Fatalf("a non-payout event must not email")
	}
}

// Integration: the owner of a real business gets the email, and the event is still forwarded to SSE. Skipped without a DB.
func TestDispatch_EmailsTheBusinessOwner(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skip("no database: " + err.Error())
	}
	defer pool.Close()
	var biz uuid.UUID
	var email string
	if err := pool.QueryRow(context.Background(), `SELECT u.business_id, u.email FROM users u JOIN roles r ON r.id = u.role_id AND r.kind = 'owner' WHERE u.email IS NOT NULL AND u.status = 'active' LIMIT 1`).Scan(&biz, &email); err != nil {
		t.Skip("no owner in the database")
	}
	em, next := &captureEmailer{}, &nextSpy{}
	d := New(pool, resolver{em}, next, slog.New(slog.NewTextHandler(io.Discard, nil)))
	payload, _ := json.Marshal(map[string]any{"payoutId": "p1", "amountMinor": 5000000, "currency": "NGN"})
	if err := d.Dispatch(context.Background(), outbox.Event{Kind: "payout.payout.completed", BusinessID: &biz, Payload: payload}); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if next.n != 1 {
		t.Fatalf("the event must still be forwarded to the SSE dispatcher")
	}
	found := false
	for _, m := range em.sent {
		for _, to := range m.To {
			if to == email && strings.Contains(m.Subject, "Payout sent") {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("the owner %s should get a 'Payout sent' email, got %+v", email, em.sent)
	}
}

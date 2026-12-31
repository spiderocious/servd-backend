// Package audit is the platform audit log (RFC §3h.i, §7a.ii): every mutating action — human or
// system — writes an append-only AuditEvent to Mongo, with 12-month retention. It is a PLATFORM
// library (not a domain module) because many modules write to it through a narrow Writer seam; the
// admin + owner read models query it. Writes are best-effort from the caller's view (an audit
// failure is logged, never blocks the mutation it records) but the Writer surfaces the error so a
// caller that wants to can react.
package audit

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/google/uuid"
)

// Action is the audited verb (RFC §3h.i enum). Open-ended: a new mutating action adds a constant.
const (
	ActionRefundIssued         = "refund_issued"
	ActionPartialRefund        = "partial_refund"
	ActionPriceChanged         = "price_changed"
	ActionStaffInvited         = "staff_invited"
	ActionMarkedSoldOut        = "marked_sold_out"
	ActionPayoutSent           = "payout_sent"
	ActionPayoutApproved       = "payout_approved"
	ActionTaxPaused            = "tax_paused"
	ActionOrderVoided          = "order_voided"
	ActionMenuPublished        = "menu_published"
	ActionRoleChanged          = "role_changed"
	ActionSignedIn             = "signed_in"
	ActionProviderSwitched     = "provider_switched"
	ActionFlagChanged          = "flag_changed"
	ActionBusinessSuspended    = "business_suspended"
	ActionBusinessReactivated  = "business_reactivated"
	ActionWebhookReplayed      = "webhook_replayed"
	ActionPayoutRetried        = "payout_retried"
	ActionImpersonated         = "impersonated"
	ActionSubscriptionAdjusted = "subscription_adjusted"
	ActionTablesBulk           = "tables_bulk"
	ActionMenuItemsBulk        = "menu_items_bulk"
	ActionMenuGroupsBulk       = "menu_groups_bulk"
)

const collectionName = "audit_events"

// Actor is who did it: a user id + role, or "system" for automated actions.
type Actor struct {
	UserID string `bson:"user_id"` // "system" for automated
	Role   string `bson:"role"`
}

// Event is one audit record (RFC §3h.i).
type Event struct {
	ID         string         `bson:"_id"`
	BusinessID string         `bson:"business_id,omitempty"` // empty for platform-level admin actions
	Actor      Actor          `bson:"actor"`
	Action     string         `bson:"action"`
	Details    map[string]any `bson:"details,omitempty"`
	Where      string         `bson:"where,omitempty"` // "register·branch" | "web·city" | "automatic"
	At         time.Time      `bson:"at"`
}

// Writer appends audit events. The one-way seam modules depend on.
type Writer interface {
	Write(ctx context.Context, e Event) error
}

// Reader queries audit events (admin + owner read models).
type Reader interface {
	List(ctx context.Context, q Query) ([]Event, error)
}

// Query filters the audit log. Zero values mean "any".
type Query struct {
	BusinessID string
	Action     string
	Since      time.Time
	Limit      int64
}

// Log is the Mongo-backed Writer+Reader.
type Log struct {
	col *mongo.Collection
}

func New(col *mongo.Collection) *Log { return &Log{col: col} }

// Write appends an event, assigning an id + timestamp when unset.
func (l *Log) Write(ctx context.Context, e Event) error {
	if e.ID == "" {
		e.ID = uuid.NewString()
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	_, err := l.col.InsertOne(ctx, e)
	return err
}

// System records a system (non-human) action for a business.
func (l *Log) System(ctx context.Context, businessID, action string, details map[string]any) error {
	return l.Write(ctx, Event{
		BusinessID: businessID, Actor: Actor{UserID: "system", Role: "system"},
		Action: action, Details: details, Where: "automatic",
	})
}

// List returns matching events, newest first.
func (l *Log) List(ctx context.Context, q Query) ([]Event, error) {
	filter := bson.M{}
	if q.BusinessID != "" {
		filter["business_id"] = q.BusinessID
	}
	if q.Action != "" {
		filter["action"] = q.Action
	}
	if !q.Since.IsZero() {
		filter["at"] = bson.M{"$gte": q.Since}
	}
	limit := q.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	cur, err := l.col.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "at", Value: -1}}).SetLimit(limit))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	out := []Event{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// EnsureIndexes creates the query indexes + a 12-month TTL on `at` (RFC §3h.i retention). Additive;
// safe on every boot. A TTL index drops events older than the retention window automatically.
func (l *Log) EnsureIndexes(ctx context.Context) error {
	ttl := int32((365 * 24 * time.Hour).Seconds())
	_, err := l.col.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "business_id", Value: 1}, {Key: "at", Value: -1}},
			Options: options.Index().SetName("audit_business_at")},
		{Keys: bson.D{{Key: "action", Value: 1}, {Key: "at", Value: -1}},
			Options: options.Index().SetName("audit_action_at")},
		{Keys: bson.D{{Key: "at", Value: 1}},
			Options: options.Index().SetName("audit_ttl").SetExpireAfterSeconds(ttl)},
	})
	return err
}

// Collection is the Mongo collection name, exported so the composition root can wire the collection.
func Collection() string { return collectionName }

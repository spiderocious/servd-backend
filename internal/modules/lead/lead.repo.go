package lead

import (
	"context"
	"errors"
	"strings"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var (
	// ErrRequestExists — a document with this request_id already exists (idempotent retry).
	ErrRequestExists = errors.New("demo: request_id exists")
	// ErrSlotTaken — the meeting slot (slot_key) is already booked.
	ErrSlotTaken = errors.New("demo: slot taken")
)

const (
	collectionName = "demo_requests"
	idxRequestID   = "uniq_request_id"
	idxSlotKey     = "uniq_slot_key"
	idxMeetingDate = "by_meeting_date"
)

// mongoRepo is the Mongo-backed Repository. Data access ONLY (RFC §2d.ii); never drops/recreates
// the collection; indexes are ensured additively.
type mongoRepo struct {
	col *mongo.Collection
}

func NewMongoRepo(col *mongo.Collection) Repository {
	return &mongoRepo{col: col}
}

func (r *mongoRepo) FindByRequestID(ctx context.Context, requestID string) (*demoDoc, error) {
	var doc demoDoc
	err := r.col.FindOne(ctx, bson.M{"request_id": requestID}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return &doc, nil
}

// BookedTimesForDate returns the set of meeting times ("HH:MM") already booked on the given date.
// Only the meeting.time field is read (projection) since that's all the availability check needs.
func (r *mongoRepo) BookedTimesForDate(ctx context.Context, date string) (map[string]bool, error) {
	cur, err := r.col.Find(ctx,
		bson.M{"meeting.date": date},
		options.Find().SetProjection(bson.M{"meeting.time": 1, "_id": 0}),
	)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)

	taken := map[string]bool{}
	for cur.Next(ctx) {
		var row struct {
			Meeting struct {
				Time string `bson:"time"`
			} `bson:"meeting"`
		}
		if err := cur.Decode(&row); err != nil {
			return nil, err
		}
		if row.Meeting.Time != "" {
			taken[row.Meeting.Time] = true
		}
	}
	if err := cur.Err(); err != nil {
		return nil, err
	}
	return taken, nil
}

func (r *mongoRepo) Insert(ctx context.Context, doc demoDoc) error {
	_, err := r.col.InsertOne(ctx, doc)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			// Tell the two unique indexes apart so the service can map to the right outcome.
			if strings.Contains(err.Error(), idxSlotKey) {
				return ErrSlotTaken
			}
			return ErrRequestExists
		}
		return err
	}
	return nil
}

// EnsureIndexes creates both unique indexes idempotently. CreateMany is a no-op for indexes that
// already exist with the same spec, so it is safe on every boot and over existing data.
//
// v2 note: the slot_key index spec is UNCHANGED (unique on slot_key) — only the stored VALUES
// changed meaning, from "mode|startsAt" (v1) to "startsAt" (v2). So no index rebuild is needed or
// done: the unique constraint keeps enforcing one booking per slot_key. A historical v1 row keyed
// "mode|startsAt" and a new v2 row keyed "startsAt" don't collide, which is intended — old
// bookings are historical and we don't migrate them (see demo-request-v2-handoff.md §Stored data).
// A separate non-unique index on meeting.date backs BookedTimesForDate (the availability lookup).
func (r *mongoRepo) EnsureIndexes(ctx context.Context) error {
	_, err := r.col.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "request_id", Value: 1}},
			Options: options.Index().SetUnique(true).SetName(idxRequestID),
		},
		{
			Keys:    bson.D{{Key: "slot_key", Value: 1}},
			Options: options.Index().SetUnique(true).SetName(idxSlotKey),
		},
		{
			Keys:    bson.D{{Key: "meeting.date", Value: 1}},
			Options: options.Index().SetName(idxMeetingDate),
		},
	})
	return err
}

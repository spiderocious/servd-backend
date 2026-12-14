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

// EnsureIndexes creates both unique indexes idempotently. CreateMany is a no-op for indexes
// that already exist with the same spec, so it is safe on every boot and over existing data.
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
	})
	return err
}

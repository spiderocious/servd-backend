package lead

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// ErrDuplicate signals a dedupe-key collision (the service turns it into CodeDuplicate).
var ErrDuplicate = errors.New("lead: duplicate")

const collectionName = "leads"

// mongoRepo is the Mongo-backed Repository. It does data access ONLY (RFC §2d.ii) — no
// business rules. It never drops or recreates the collection; indexes are ensured additively.
type mongoRepo struct {
	col *mongo.Collection
}

// NewMongoRepo builds the repo from a collection handle.
func NewMongoRepo(col *mongo.Collection) Repository {
	return &mongoRepo{col: col}
}

func (r *mongoRepo) Insert(ctx context.Context, doc leadDoc) error {
	_, err := r.col.InsertOne(ctx, doc)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return ErrDuplicate
		}
		return err
	}
	return nil
}

// EnsureIndexes creates a unique index on email_lower (dedupe) idempotently. CreateOne is a
// no-op if an equivalent index already exists, so this is safe to run every boot and never
// touches existing data.
func (r *mongoRepo) EnsureIndexes(ctx context.Context) error {
	_, err := r.col.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "email_lower", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("uniq_email_lower").SetSparse(true),
	})
	return err
}

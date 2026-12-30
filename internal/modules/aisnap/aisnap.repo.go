package aisnap

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const collectionName = "aisnap_jobs"

// mongoRepo is the Mongo-backed Repository (RFC §2d.ii — data access only; never drops the
// collection; indexes ensured additively).
type mongoRepo struct {
	col *mongo.Collection
}

func NewMongoRepo(col *mongo.Collection) Repository { return &mongoRepo{col: col} }

func (r *mongoRepo) Insert(ctx context.Context, d jobDoc) error {
	_, err := r.col.InsertOne(ctx, d)
	return err
}

func (r *mongoRepo) Get(ctx context.Context, businessID, id string) (jobDoc, bool, error) {
	var d jobDoc
	err := r.col.FindOne(ctx, bson.M{"_id": id, "business_id": businessID}).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return jobDoc{}, false, nil
	}
	if err != nil {
		return jobDoc{}, false, err
	}
	return d, true, nil
}

func (r *mongoRepo) List(ctx context.Context, businessID string, limit int64) ([]jobDoc, error) {
	cur, err := r.col.Find(ctx, bson.M{"business_id": businessID},
		options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}}).SetLimit(limit))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	out := []jobDoc{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *mongoRepo) Update(ctx context.Context, d jobDoc) error {
	_, err := r.col.ReplaceOne(ctx, bson.M{"_id": d.ID, "business_id": d.BusinessID}, d)
	return err
}

// EnsureIndexes creates the by-business index idempotently (CreateMany is a no-op for an existing
// matching index, so it is safe on every boot).
func (r *mongoRepo) EnsureIndexes(ctx context.Context) error {
	_, err := r.col.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "business_id", Value: 1}, {Key: "created_at", Value: -1}},
			Options: options.Index().SetName("aisnap_business_created")},
		// A draft carries draft_expires_at; Mongo's TTL monitor deletes the document once it passes (only drafts
		// have the field, so submitted jobs are never expired).
		{Keys: bson.D{{Key: "draft_expires_at", Value: 1}},
			Options: options.Index().SetName("aisnap_draft_ttl").SetExpireAfterSeconds(0)},
	})
	return err
}

// Delete removes one job (a discarded draft). Tenant-scoped on business_id.
func (r *mongoRepo) Delete(ctx context.Context, businessID, id string) error {
	_, err := r.col.DeleteOne(ctx, bson.M{"_id": id, "business_id": businessID})
	return err
}

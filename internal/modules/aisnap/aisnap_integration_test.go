//go:build integration

// AI-Snap integration tests prove the job lifecycle against a live Mongo (jobs) + Postgres (the
// publish target): create stores an `uploaded`→`review` job in Mongo with the mock-extracted dishes,
// and publish writes the selected dishes as real menu rows (group → category → items) and flips the
// job to `published` with the created item ids. A test-local publisher writes the menu rows directly
// on the harness pool (the server's real adapter is exercised by the full build); this test's job is
// the Mongo round-trip + the publish wiring. Behind the `integration` tag.
package aisnap

import (
	"context"
	"testing"

	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// livePublisher writes menu rows straight to Postgres (a test double for the menu module's authoring
// surface). It proves the dishes land as real rows; the menu module's own tests cover its logic.
type livePublisher struct{ pool *pgxpool.Pool }

func (p livePublisher) EnsureGroup(ctx context.Context, businessID uuid.UUID, branchID, groupID *uuid.UUID) (uuid.UUID, error) {
	if groupID != nil {
		return *groupID, nil
	}
	var id uuid.UUID
	err := p.pool.QueryRow(ctx,
		`INSERT INTO menu_groups (business_id, branch_id, name, live) VALUES ($1,$2,'AI-Snap import',false) RETURNING id`,
		businessID, branchID).Scan(&id)
	return id, err
}
func (p livePublisher) CreateCategory(ctx context.Context, businessID, groupID uuid.UUID, name string) (uuid.UUID, error) {
	var id uuid.UUID
	err := p.pool.QueryRow(ctx,
		`INSERT INTO categories (menu_group_id, business_id, name, visible, sort_order) VALUES ($1,$2,$3,true,0) RETURNING id`,
		groupID, businessID, name).Scan(&id)
	return id, err
}
func (p livePublisher) CreateItem(ctx context.Context, businessID, groupID, categoryID uuid.UUID, name string, priceMinor int64) (PublishedItem, error) {
	var id uuid.UUID
	err := p.pool.QueryRow(ctx,
		`INSERT INTO items (business_id, menu_group_id, category_id, name, status, base_price_minor, sort_order)
		 VALUES ($1,$2,$3,$4,'available',$5,0) RETURNING id`,
		businessID, groupID, categoryID, name, priceMinor).Scan(&id)
	if err != nil {
		return PublishedItem{}, err
	}
	return PublishedItem{ID: id.String(), Name: name}, nil
}

// staticVision / entitledGate / mongoOutbox are inert seams for the integration test.
type staticVision struct{ v providers.MenuVision }

func (s staticVision) Vision(ctx context.Context) (providers.MenuVision, error) { return s.v, nil }

type entitledGate struct{}

func (entitledGate) FeatureEnabled(ctx context.Context, businessID uuid.UUID, feature string) (bool, error) {
	return true, nil
}

type noopOutbox struct{}

func (noopOutbox) Enqueue(ctx context.Context, kind string, _, _ *uuid.UUID, _ any) error { return nil }

func seedBusinessBranch(t *testing.T, h *testinfra.Harness) (uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	var biz, branch uuid.UUID
	if err := h.Pool.QueryRow(ctx, `INSERT INTO businesses (name, slug) VALUES ('Snap Diner','snap-diner') RETURNING id`).Scan(&biz); err != nil {
		t.Fatalf("seed business: %v", err)
	}
	if err := h.Pool.QueryRow(ctx, `INSERT INTO branches (business_id, name, is_default) VALUES ($1,'Main',true) RETURNING id`, biz).Scan(&branch); err != nil {
		t.Fatalf("seed branch: %v", err)
	}
	return biz, branch
}

func liveService(h *testinfra.Harness) *service {
	repo := NewMongoRepo(h.Mongo.Collection(collectionName))
	// clean the Mongo collection so a shared test server doesn't carry jobs between runs.
	_, _ = h.Mongo.Collection(collectionName).DeleteMany(context.Background(), map[string]any{})
	return NewService(repo, staticVision{v: providers.NewMockVision(testLog)}, entitledGate{},
		livePublisher{pool: h.Pool}, noopOutbox{}, "NGN", testLog)
}

func TestIntegration_AiSnap_CreateExtractsAndStoresInMongo(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, _ := seedBusinessBranch(t, h)
	svc := liveService(h)

	res := svc.CreateJob(ctx, biz, CreateJobReq{ImageRefs: []string{"menu-page-1.jpg"}})
	if !res.IsOk() {
		t.Fatalf("create: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	if res.Value().Status != StatusReview {
		t.Fatalf("status=%s want review", res.Value().Status)
	}
	// round-trips from Mongo via Get
	got := svc.GetJob(ctx, biz, res.Value().ID)
	if !got.IsOk() {
		t.Fatalf("get: %s", got.Failure().Code.Identity)
	}
	if len(got.Value().Extracted) != 1 || len(got.Value().Extracted[0].Dishes) != 2 {
		t.Fatalf("extracted shape from mongo = %+v", got.Value().Extracted)
	}
}

func TestIntegration_AiSnap_PublishWritesMenuItems(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz, branch := seedBusinessBranch(t, h)
	svc := liveService(h)

	created := svc.CreateJob(ctx, biz, CreateJobReq{ImageRefs: []string{"menu.jpg"}, BranchID: strPtr(branch.String())})
	id := created.Value().ID

	res := svc.Publish(ctx, biz, id, PublishReq{Selections: []Selection{
		{CategoryIndex: 0, DishIndex: 0},
		{CategoryIndex: 0, DishIndex: 1},
	}})
	if !res.IsOk() {
		t.Fatalf("publish: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	if res.Value().Status != StatusPublished || len(res.Value().PublishedItemIDs) != 2 {
		t.Fatalf("published status=%s ids=%d", res.Value().Status, len(res.Value().PublishedItemIDs))
	}

	// the two dishes are now real menu items under an AI-Snap import group
	var items int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM items WHERE business_id=$1`, biz).Scan(&items)
	if items != 2 {
		t.Fatalf("menu items = %d, want 2", items)
	}
	var grp int
	h.Pool.QueryRow(ctx, `SELECT count(*) FROM menu_groups WHERE business_id=$1 AND name='AI-Snap import'`, biz).Scan(&grp)
	if grp != 1 {
		t.Fatalf("import groups = %d, want 1", grp)
	}

	// publishing again is rejected
	again := svc.Publish(ctx, biz, id, PublishReq{Selections: []Selection{{CategoryIndex: 0, DishIndex: 0}}})
	if again.IsOk() || again.Failure().Code.Identity != CodeAlreadyPublished.Identity {
		t.Fatalf("expected already-published, got %+v", again)
	}
}

func strPtr(s string) *string { return &s }

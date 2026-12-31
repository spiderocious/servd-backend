// Package businesscopy deep-copies a restaurant's menu and/or table layout from a SOURCE business into a
// TARGET business — the sprint 021 "add a branch" copy-over (D6). The identity module provisions the new
// business + profile copy synchronously and enqueues `identity.business.copy_requested`; the worker calls
// Copier here to clone the menu graph and tables.
//
// The clone is done entirely in SQL inside ONE transaction, using per-level id-mapping temp tables
// (old_id → new_id). Each level inserts `new_id` rows and joins the parent map to re-point foreign keys;
// business_id/branch_id are rewritten to the target, and tables get a fresh id with NO slug (a QR token is
// minted per table on first use). Idempotent at the business level: the menu half is skipped if the target
// already has menu groups, the tables half if it already has tables — so a retried event never double-copies.
package businesscopy

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Copier struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Copier { return &Copier{pool: pool} }

// Request is what the worker passes through from the copy_requested event.
type Request struct {
	SourceBusinessID uuid.UUID
	TargetBusinessID uuid.UUID
	CopyMenu         bool
	CopyTables       bool
}

// Copy runs the requested clone(s) in a single transaction. No-op when neither flag is set.
func (c *Copier) Copy(ctx context.Context, req Request) error {
	if !req.CopyMenu && !req.CopyTables {
		return nil
	}
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rolled back unless Commit succeeds

	var targetBranch uuid.UUID
	if err := tx.QueryRow(ctx,
		`SELECT id FROM branches WHERE business_id=$1 AND is_default=true LIMIT 1`, req.TargetBusinessID,
	).Scan(&targetBranch); err != nil {
		return fmt.Errorf("target default branch: %w", err)
	}

	if req.CopyMenu {
		if err := copyMenu(ctx, tx, req.SourceBusinessID, req.TargetBusinessID, targetBranch); err != nil {
			return fmt.Errorf("copy menu: %w", err)
		}
	}
	if req.CopyTables {
		if err := copyTables(ctx, tx, req.SourceBusinessID, req.TargetBusinessID, targetBranch); err != nil {
			return fmt.Errorf("copy tables: %w", err)
		}
	}
	return tx.Commit(ctx)
}

// copyMenu clones the whole menu graph via per-level `INSERT ... SELECT ... RETURNING` into id-map temp
// tables. Order: menu_groups → {variation_sets→variations, side_sets→sides, categories} → items.
func copyMenu(ctx context.Context, tx pgx.Tx, src, tgt, tgtBranch uuid.UUID) error {
	var existing int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM menu_groups WHERE business_id=$1`, tgt).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return nil // already copied (retry) — don't duplicate
	}

	// Temp map tables (old→new id) + staging tables, created one statement at a time (pgx's parameterised
	// Exec allows only ONE statement per call).
	stmts := []string{
		`CREATE TEMP TABLE map_mg  (old uuid primary key, new uuid not null) ON COMMIT DROP`,
		`CREATE TEMP TABLE map_vs  (old uuid primary key, new uuid not null) ON COMMIT DROP`,
		`CREATE TEMP TABLE map_ss  (old uuid primary key, new uuid not null) ON COMMIT DROP`,
		`CREATE TEMP TABLE map_cat (old uuid primary key, new uuid not null) ON COMMIT DROP`,
		`CREATE TEMP TABLE stage_mg  (src uuid, new uuid default gen_random_uuid(), name text, color text, z_order int, live bool, schedule jsonb) ON COMMIT DROP`,
		`CREATE TEMP TABLE stage_vs  (src uuid, new uuid default gen_random_uuid(), mg_new uuid, name text) ON COMMIT DROP`,
		`CREATE TEMP TABLE stage_ss  (src uuid, new uuid default gen_random_uuid(), mg_new uuid, name text) ON COMMIT DROP`,
		`CREATE TEMP TABLE stage_cat (src uuid, new uuid default gen_random_uuid(), mg_new uuid, name text, sort_order int, visible bool) ON COMMIT DROP`,
	}
	for _, s := range stmts {
		if _, err := tx.Exec(ctx, s); err != nil {
			return err
		}
	}

	// menu_groups — stage (src_id → new_id) for an EXACT id-map, then insert copies + fill map_mg.
	for _, s := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO stage_mg (src, name, color, z_order, live, schedule)
		   SELECT id, name, color, z_order, live, schedule FROM menu_groups WHERE business_id=$1`, []any{src}},
		{`INSERT INTO menu_groups (id, business_id, branch_id, name, color, z_order, live, schedule)
		   SELECT new, $1, $2, name, color, z_order, live, schedule FROM stage_mg`, []any{tgt, tgtBranch}},
		{`INSERT INTO map_mg (old, new) SELECT src, new FROM stage_mg`, nil},

		// variation_sets (+ variations)
		{`INSERT INTO stage_vs (src, mg_new, name)
		   SELECT s.id, m.new, s.name FROM variation_sets s JOIN map_mg m ON m.old=s.menu_group_id WHERE s.business_id=$1`, []any{src}},
		{`INSERT INTO variation_sets (id, business_id, menu_group_id, name) SELECT new, $1, mg_new, name FROM stage_vs`, []any{tgt}},
		{`INSERT INTO map_vs (old, new) SELECT src, new FROM stage_vs`, nil},
		{`INSERT INTO variations (id, variation_set_id, label, price_minor, sort_order)
		   SELECT gen_random_uuid(), m.new, v.label, v.price_minor, v.sort_order FROM variations v JOIN map_vs m ON m.old=v.variation_set_id`, nil},

		// side_sets (+ sides)
		{`INSERT INTO stage_ss (src, mg_new, name)
		   SELECT s.id, m.new, s.name FROM side_sets s JOIN map_mg m ON m.old=s.menu_group_id WHERE s.business_id=$1`, []any{src}},
		{`INSERT INTO side_sets (id, business_id, menu_group_id, name) SELECT new, $1, mg_new, name FROM stage_ss`, []any{tgt}},
		{`INSERT INTO map_ss (old, new) SELECT src, new FROM stage_ss`, nil},
		{`INSERT INTO sides (id, side_set_id, label, price_minor, sort_order)
		   SELECT gen_random_uuid(), m.new, s.label, s.price_minor, s.sort_order FROM sides s JOIN map_ss m ON m.old=s.side_set_id`, nil},

		// categories
		{`INSERT INTO stage_cat (src, mg_new, name, sort_order, visible)
		   SELECT c.id, m.new, c.name, c.sort_order, c.visible FROM categories c JOIN map_mg m ON m.old=c.menu_group_id WHERE c.business_id=$1`, []any{src}},
		{`INSERT INTO categories (id, business_id, menu_group_id, name, sort_order, visible) SELECT new, $1, mg_new, name, sort_order, visible FROM stage_cat`, []any{tgt}},
		{`INSERT INTO map_cat (old, new) SELECT src, new FROM stage_cat`, nil},
	} {
		if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
			return err
		}
	}

	// items — the leaf, re-pointing category/menu_group/variation_set/side_set at the copies.
	if _, err := tx.Exec(ctx, `
		INSERT INTO items (id, business_id, name, description, category_id, menu_group_id, variation_set_id,
		                   side_set_id, base_price_minor, prep_minutes, photo_url, status, popular, sort_order, tag)
		SELECT gen_random_uuid(), $2, i.name, i.description, mc.new, mg.new, mvs.new, mss.new,
		       i.base_price_minor, i.prep_minutes, i.photo_url, i.status, i.popular, i.sort_order, i.tag
		FROM items i
		JOIN map_cat mc ON mc.old=i.category_id
		JOIN map_mg  mg ON mg.old=i.menu_group_id
		LEFT JOIN map_vs mvs ON mvs.old=i.variation_set_id
		LEFT JOIN map_ss mss ON mss.old=i.side_set_id
		WHERE i.business_id=$1`, src, tgt); err != nil {
		return err
	}
	return nil
}

// copyTables clones areas then tables, remapping area + branch, giving each table a fresh id and no slug.
func copyTables(ctx context.Context, tx pgx.Tx, src, tgt, tgtBranch uuid.UUID) error {
	var existing int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM tables WHERE business_id=$1`, tgt).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return nil
	}
	for _, s := range []struct {
		sql  string
		args []any
	}{
		{`CREATE TEMP TABLE map_area (old uuid primary key, new uuid not null) ON COMMIT DROP`, nil},
		{`CREATE TEMP TABLE stage_area (src uuid, new uuid default gen_random_uuid(), name text, sort_order int) ON COMMIT DROP`, nil},
		{`INSERT INTO stage_area (src, name, sort_order) SELECT id, name, sort_order FROM areas WHERE business_id=$1`, []any{src}},
		{`INSERT INTO areas (id, business_id, branch_id, name, sort_order) SELECT new, $1, $2, name, sort_order FROM stage_area`, []any{tgt, tgtBranch}},
		{`INSERT INTO map_area (old, new) SELECT src, new FROM stage_area`, nil},
	} {
		if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
			return err
		}
	}
	// tables: fresh id, NO slug (QR minted per table on first use); area re-pointed via map_area.
	if _, err := tx.Exec(ctx, `
		INSERT INTO tables (id, business_id, branch_id, area_id, label, seats, status, note, tag, qr_style, require_guest_name, pay_timing)
		SELECT gen_random_uuid(), $2, $3, ma.new, t.label, t.seats, t.status, t.note, t.tag, t.qr_style, t.require_guest_name, t.pay_timing
		FROM tables t LEFT JOIN map_area ma ON ma.old=t.area_id
		WHERE t.business_id=$1`, src, tgt, tgtBranch); err != nil {
		return err
	}
	return nil
}


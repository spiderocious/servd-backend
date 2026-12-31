package table

import (
	"context"
	"errors"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepo struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{pool: pool, q: db.New(pool)} }

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func (r *pgRepo) Create(ctx context.Context, p db.CreateTableParams) (db.Table, error) {
	return r.q.CreateTable(ctx, p)
}
func (r *pgRepo) Get(ctx context.Context, businessID, id uuid.UUID) (db.Table, bool, error) {
	t, err := r.q.GetTable(ctx, db.GetTableParams{ID: id, BusinessID: businessID})
	if noRows(err) {
		return db.Table{}, false, nil
	}
	return t, err == nil, err
}
func (r *pgRepo) ListForBusiness(ctx context.Context, businessID uuid.UUID, f TableListFilter) ([]db.Table, error) {
	return r.q.ListTablesForBusiness(ctx, db.ListTablesForBusinessParams{
		BusinessID: businessID,
		Status:     f.Status,
		AreaID:     optUUID(f.AreaID),
	})
}
func (r *pgRepo) ListForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.Table, error) {
	return r.q.ListTablesForBranch(ctx, db.ListTablesForBranchParams{BusinessID: businessID, BranchID: branchID})
}
func (r *pgRepo) Update(ctx context.Context, p db.UpdateTableParams) (db.Table, error) {
	return r.q.UpdateTable(ctx, p)
}
func (r *pgRepo) SetStatus(ctx context.Context, businessID, id uuid.UUID, status string) error {
	return r.q.SetTableStatus(ctx, db.SetTableStatusParams{Status: status, ID: id, BusinessID: businessID})
}
func (r *pgRepo) Delete(ctx context.Context, businessID, id uuid.UUID) error {
	return r.q.DeleteTable(ctx, db.DeleteTableParams{ID: id, BusinessID: businessID})
}

func (r *pgRepo) CreateToken(ctx context.Context, token string, tableID, branchID, businessID uuid.UUID) error {
	_, err := r.q.CreateTableToken(ctx, db.CreateTableTokenParams{
		Token: token, TableID: tableID, BranchID: branchID, BusinessID: businessID})
	return err
}
func (r *pgRepo) GetActiveToken(ctx context.Context, tableID uuid.UUID) (db.TableToken, bool, error) {
	tok, err := r.q.GetActiveTokenForTable(ctx, tableID)
	if noRows(err) {
		return db.TableToken{}, false, nil
	}
	return tok, err == nil, err
}
func (r *pgRepo) DeactivateTokens(ctx context.Context, tableID uuid.UUID) error {
	return r.q.DeactivateTokensForTable(ctx, tableID)
}
func (r *pgRepo) ActiveTokensForBusiness(ctx context.Context, businessID uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := r.q.ListActiveTokensForBusiness(ctx, businessID)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]string, len(rows))
	for _, row := range rows {
		out[row.TableID] = row.Token
	}
	return out, nil
}
func (r *pgRepo) ResolveToken(ctx context.Context, token string) (db.TableToken, bool, error) {
	tok, err := r.q.ResolveTableToken(ctx, token)
	if noRows(err) {
		return db.TableToken{}, false, nil
	}
	return tok, err == nil, err
}

func (r *pgRepo) SlugTaken(ctx context.Context, slug string, excludeID uuid.UUID) (bool, error) {
	return r.q.TableSlugTaken(ctx, db.TableSlugTakenParams{Slug: slug, ExcludeID: excludeID})
}
func (r *pgRepo) TokenCodeTaken(ctx context.Context, token string) (bool, error) {
	return r.q.TokenCodeTaken(ctx, token)
}
func (r *pgRepo) ResolveSlug(ctx context.Context, slug string) (db.ResolveTableSlugRow, bool, error) {
	row, err := r.q.ResolveTableSlug(ctx, slug)
	if noRows(err) {
		return db.ResolveTableSlugRow{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) ClearMenuGroups(ctx context.Context, tableID uuid.UUID) error {
	return r.q.ClearTableMenuGroups(ctx, tableID)
}
func (r *pgRepo) AssignMenuGroup(ctx context.Context, menuGroupID, tableID uuid.UUID) error {
	return r.q.AssignTableMenuGroup(ctx, db.AssignTableMenuGroupParams{MenuGroupID: menuGroupID, TableID: tableID})
}
func (r *pgRepo) ListMenuGroups(ctx context.Context, tableID uuid.UUID) ([]uuid.UUID, error) {
	return r.q.ListTableMenuGroups(ctx, tableID)
}

func (r *pgRepo) RecordScan(ctx context.Context, businessID, branchID, tableID uuid.UUID, uaClass string) error {
	return r.q.RecordTableScan(ctx, db.RecordTableScanParams{
		BusinessID: businessID, BranchID: branchID, TableID: tableID, UaClass: uaClass})
}
func (r *pgRepo) CountScansSince(ctx context.Context, tableID uuid.UUID, since time.Time) (int64, error) {
	return r.q.CountTableScansSince(ctx, db.CountTableScansSinceParams{TableID: tableID, Since: since})
}
func (r *pgRepo) CountBusinessScansSince(ctx context.Context, businessID uuid.UUID, since time.Time) (int64, error) {
	return r.q.CountBusinessScansSince(ctx, db.CountBusinessScansSinceParams{BusinessID: businessID, Since: since})
}

// optUUID maps an optional uuid to pgtype.UUID for a nullable column.
func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

// trimOptText trims an optional text field; a blank result becomes nil so it stores as SQL NULL
// rather than an empty string (FLAG-12 tag/note).
func trimOptText(p *string) *string {
	if p == nil {
		return nil
	}
	t := strings.TrimSpace(*p)
	if t == "" {
		return nil
	}
	return &t
}

func (r *pgRepo) ListPage(ctx context.Context, businessID uuid.UUID, f TableListFilter, limit, offset int32) ([]db.Table, int64, error) {
	rows, err := r.q.ListTablesPage(ctx, db.ListTablesPageParams{
		BusinessID: businessID, Status: f.Status, AreaID: optUUID(f.AreaID), Search: f.Search, RowOffset: offset, Lim: limit,
	})
	if err != nil {
		return nil, 0, err
	}
	n, err := r.q.CountTablesPage(ctx, db.CountTablesPageParams{
		BusinessID: businessID, Status: f.Status, AreaID: optUUID(f.AreaID), Search: f.Search,
	})
	return rows, n, err
}

func (r *pgRepo) ListIDsMatching(ctx context.Context, businessID uuid.UUID, f TableListFilter, limit int32) ([]uuid.UUID, error) {
	return r.q.ListTableIDsMatching(ctx, db.ListTableIDsMatchingParams{
		BusinessID: businessID, Status: f.Status, AreaID: optUUID(f.AreaID), Search: f.Search, Lim: limit,
	})
}

func idStrings(ids []uuid.UUID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

func (r *pgRepo) MenuGroupsForTables(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	out := map[uuid.UUID][]uuid.UUID{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.q.MenuGroupLinksForTables(ctx, idStrings(ids))
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.TableID] = append(out[row.TableID], row.MenuGroupID)
	}
	return out, nil
}

func (r *pgRepo) ScansTodayForTables(ctx context.Context, businessID uuid.UUID, ids []uuid.UUID, since time.Time) (map[uuid.UUID]int64, error) {
	out := map[uuid.UUID]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.q.ScansTodayForTables(ctx, db.ScansTodayForTablesParams{BusinessID: businessID, TableIds: idStrings(ids), Since: since})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.TableID] = row.N
	}
	return out, nil
}

func (r *pgRepo) AreaInBusiness(ctx context.Context, businessID, areaID uuid.UUID) (bool, error) {
	return r.q.AreaInBusiness(ctx, db.AreaInBusinessParams{ID: areaID, BusinessID: businessID})
}

func (r *pgRepo) BranchInBusiness(ctx context.Context, businessID, branchID uuid.UUID) (bool, error) {
	return r.q.BranchInBusiness(ctx, db.BranchInBusinessParams{ID: branchID, BusinessID: businessID})
}

func (r *pgRepo) MenuGroupInBusiness(ctx context.Context, businessID, groupID uuid.UUID) (bool, error) {
	return r.q.MenuGroupInBusiness(ctx, db.MenuGroupInBusinessParams{ID: groupID, BusinessID: businessID})
}

package table

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/messages"
	"strings"
	"time"
	"unicode/utf8"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

type service struct {
	repo      Repository
	occupancy OccupancyLookup // optional cross-module read for live occupancy on the owner list; may be nil
	guestBase string          // <guestBase>/m/<code> is the printed QR short-link (landing redirects it to the guest app)
	now       func() time.Time
	audit     audit.Writer // optional: bulk actions write ONE audit entry per batch
}

func NewService(repo Repository, guestBase string) *service {
	return &service{repo: repo, guestBase: strings.TrimRight(guestBase, "/"), now: time.Now}
}

// WithOccupancy wires the occupancy lookup (composition root). Without it the owner list still works,
// it just omits the occupancy overlay.
// WithAudit wires the audit writer (composition root). Without it bulk actions still run, unaudited.
func (s *service) WithAudit(a audit.Writer) *service { s.audit = a; return s }

func (s *service) WithOccupancy(o OccupancyLookup) *service { s.occupancy = o; return s }

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// qrLink is the guest short link for a table: its custom slug when it has one, else its QR code.
func (s *service) qrLink(slug *string, token string) *string {
	code := token
	if slug != nil && *slug != "" {
		code = *slug
	}
	if code == "" {
		return nil
	}
	u := s.guestBase + "/m/" + code
	return &u
}

// withQR fills a single table view's QR link from its active token (one indexed read). A lookup failure
// just leaves the link null — it must never fail the call the view belongs to.
func (s *service) withQR(ctx context.Context, v TableView) TableView {
	id, err := uuid.Parse(v.ID)
	if err != nil {
		return v
	}
	if tok, ok, err := s.repo.GetActiveToken(ctx, id); err == nil && ok {
		v.QRURL = s.qrLink(v.Slug, tok.Token)
	}
	return v
}

// ============================ create / list / get ============================

// Create makes a table and mints its QR token in a best-effort follow-up (a table with no token is
// still a valid table; the owner can re-issue its QR). seats defaults to 2 when not given.
func (s *service) Create(ctx context.Context, businessID uuid.UUID, req CreateTableReq) httpx.ServiceResult[TableView] {
	branchID, err := uuid.Parse(strings.TrimSpace(req.BranchID))
	if err != nil {
		return failFields[TableView](CodeValidation, map[string]string{"branchId": "invalid"})
	}
	if strings.TrimSpace(req.Label) == "" {
		return failFields[TableView](CodeValidation, map[string]string{"label": "required"})
	}
	if f := validateTableBasics(req.Label, req.Seats); f != nil {
		return failFields[TableView](CodeValidation, f)
	}
	seats := req.Seats
	if seats <= 0 {
		seats = 2
	}
	var areaID *uuid.UUID
	if req.AreaID != nil && strings.TrimSpace(*req.AreaID) != "" {
		a, err := uuid.Parse(strings.TrimSpace(*req.AreaID))
		if err != nil {
			return failFields[TableView](CodeValidation, map[string]string{"areaId": "invalid"})
		}
		areaID = &a
	}
	// QA (sprint 022): the branch and area must be this restaurant's own.
	if ok, cerr := s.repo.BranchInBusiness(ctx, businessID, branchID); cerr != nil {
		return persist[TableView]("check branch", cerr)
	} else if !ok {
		return failFields[TableView](CodeValidation, map[string]string{"branchId": "unknown branch"})
	}
	if areaID != nil {
		if ok, cerr := s.repo.AreaInBusiness(ctx, businessID, *areaID); cerr != nil {
			return persist[TableView]("check area", cerr)
		} else if !ok {
			return failFields[TableView](CodeValidation, map[string]string{"areaId": "unknown area"})
		}
	}
	// note-2 #42: slug / QR style / guest-name gate.
	var slug *string
	if req.Slug != nil {
		sl, f := s.resolveSlugInput(ctx, *req.Slug, uuid.Nil)
		if f != nil {
			return httpx.Err[TableView](*f)
		}
		slug = sl
	}
	style := DefaultQRStyle()
	if req.QRStyle != nil {
		st, fields := validateQRStyle(*req.QRStyle)
		if fields != nil {
			return failFields[TableView](CodeValidation, fields)
		}
		style = st
	}
	styleJSON, err := json.Marshal(style)
	if err != nil {
		return persist[TableView]("encode qr style", err)
	}
	t, err := s.repo.Create(ctx, db.CreateTableParams{
		BusinessID: businessID, BranchID: branchID, AreaID: optUUID(areaID), Label: strings.TrimSpace(req.Label), Seats: seats,
		Tag: trimOptText(req.Tag), Note: trimOptText(req.Note),
		Slug: slug, QrStyle: string(styleJSON), RequireGuestName: req.RequireGuestName != nil && *req.RequireGuestName,
		PayTiming: payTimingOrDefault(req.PayTiming),
	})
	if err != nil {
		return persist[TableView]("create table", err)
	}
	// mint its first QR token (best-effort; QR endpoint re-issues if this ever missed).
	token := newToken()
	v := toTableView(t)
	if err := s.repo.CreateToken(ctx, token, t.ID, branchID, businessID); err == nil {
		v.QRURL = s.qrLink(v.Slug, token)
	}
	return httpx.Ok(v, CodeTableCreated)
}

func (s *service) List(ctx context.Context, businessID uuid.UUID, f TableListFilter) httpx.ServiceResult[[]TableView] {
	rows, err := s.repo.ListForBusiness(ctx, businessID, f)
	if err != nil {
		return persist[[]TableView]("list tables", err)
	}
	// Live-occupancy overlay (best-effort): one read of the business's open sessions, so the owner UI
	// can hide "open for walk-in" on a table that already has one. A lookup failure must not sink the
	// list — tables still render, just without the overlay.
	var occ map[uuid.UUID]Occupancy
	if s.occupancy != nil {
		if m, oerr := s.occupancy.OpenSessionsForBusiness(ctx, businessID); oerr == nil {
			occ = m
		}
	}
	// Every row's QR link from ONE token read (best-effort: a failure leaves the links null).
	tokens, _ := s.repo.ActiveTokensForBusiness(ctx, businessID)
	out := make([]TableView, 0, len(rows))
	for _, t := range rows {
		v := toTableView(t)
		v.QRURL = s.qrLink(t.Slug, tokens[t.ID])
		if o, ok := occ[t.ID]; ok {
			v.Occupancy = &TableOccupancyView{
				SessionID: o.SessionID.String(), SeatedCount: o.SeatedCount, OpenedAt: iso(o.OpenedAt),
			}
		}
		out = append(out, v)
	}
	return httpx.Ok(out, CodeTableList)
}

// lagosMidnight is the start of the current day in Lagos time (the owner's "scans today" window).
func lagosMidnight(now time.Time) time.Time {
	l := now.In(time.FixedZone("WAT", 3600))
	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, l.Location())
}

// ListPage is the numbered, server-side-filtered owner list (C-02): one page + the total, each row carrying
// its QR link, menu groups and today's scans. pageSize is clamped to {10,25,50}.
func (s *service) ListPage(ctx context.Context, businessID uuid.UUID, f TableListFilter, page, pageSize int32) httpx.ServiceResult[TablePageView] {
	switch pageSize {
	case 10, 25, 50:
	default:
		pageSize = 10
	}
	if page < 1 {
		page = 1
	}
	rows, total, err := s.repo.ListPage(ctx, businessID, f, pageSize, (page-1)*pageSize)
	if err != nil {
		return persist[TablePageView]("list tables page", err)
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, t := range rows {
		ids = append(ids, t.ID)
	}
	groups, _ := s.repo.MenuGroupsForTables(ctx, ids)
	scans, _ := s.repo.ScansTodayForTables(ctx, businessID, ids, lagosMidnight(s.now()))
	var occ map[uuid.UUID]Occupancy
	if s.occupancy != nil {
		if m, oerr := s.occupancy.OpenSessionsForBusiness(ctx, businessID); oerr == nil {
			occ = m
		}
	}
	tokens, _ := s.repo.ActiveTokensForBusiness(ctx, businessID)
	out := TablePageView{Tables: make([]TableView, 0, len(rows)), Total: total, Page: page, PageSize: pageSize}
	for _, t := range rows {
		v := toTableView(t)
		v.QRURL = s.qrLink(t.Slug, tokens[t.ID])
		for _, g := range groups[t.ID] {
			v.MenuGroupIDs = append(v.MenuGroupIDs, g.String())
		}
		n := scans[t.ID]
		v.ScansToday = &n
		if o, ok := occ[t.ID]; ok {
			v.Occupancy = &TableOccupancyView{SessionID: o.SessionID.String(), SeatedCount: o.SeatedCount, OpenedAt: iso(o.OpenedAt)}
		}
		out.Tables = append(out.Tables, v)
	}
	return httpx.Ok(out, CodeTableList)
}

// Bulk runs one action over many tables (C-02). Everything is validated BEFORE anything runs (action, ids,
// payload, the target area's tenancy); then each table is processed independently with its own result, so a
// partial failure is reported per table. An "all matching" selection re-evaluates its filters NOW (not from a
// stale count). One audit entry records the batch. Tenant scoping: every id goes through the per-table
// service methods, which are business-scoped — an id from another business simply reports "not found".
func (s *service) Bulk(ctx context.Context, businessID uuid.UUID, actor string, req BulkReq) httpx.ServiceResult[BulkResult] {
	action := strings.TrimSpace(req.Action)
	switch action {
	case BulkPause, BulkResume, BulkDelete, BulkMoveArea, BulkMenuGroups:
	default:
		return fail[BulkResult](CodeBulkBadAction)
	}
	// payload validation first
	var areaID *uuid.UUID
	var groupIDs []uuid.UUID
	if action == BulkMoveArea && req.Payload.AreaID != nil && strings.TrimSpace(*req.Payload.AreaID) != "" {
		a, err := uuid.Parse(strings.TrimSpace(*req.Payload.AreaID))
		if err != nil {
			return failFields[BulkResult](CodeValidation, map[string]string{"areaId": "invalid"})
		}
		ok, err := s.repo.AreaInBusiness(ctx, businessID, a)
		if err != nil {
			return persist[BulkResult]("check area", err)
		}
		if !ok {
			return failFields[BulkResult](CodeValidation, map[string]string{"areaId": "unknown area"})
		}
		areaID = &a
	}
	if action == BulkMenuGroups {
		for _, raw := range req.Payload.MenuGroupIDs {
			g, err := uuid.Parse(strings.TrimSpace(raw))
			if err != nil {
				return failFields[BulkResult](CodeValidation, map[string]string{"menuGroupIds": "contains an invalid id"})
			}
			groupIDs = append(groupIDs, g)
		}
	}
	// resolve the target ids
	var ids []uuid.UUID
	if req.All {
		f := TableListFilter{}
		switch st := strings.TrimSpace(req.Filters.Status); st {
		case StatusActive, StatusPaused, StatusInactive:
			f.Status = &st
		}
		if a := strings.TrimSpace(req.Filters.Area); a != "" {
			if id, err := uuid.Parse(a); err == nil {
				f.AreaID = &id
			}
		}
		if q := strings.TrimSpace(req.Filters.Q); q != "" {
			f.Search = &q
		}
		got, err := s.repo.ListIDsMatching(ctx, businessID, f, BulkMaxTables+1)
		if err != nil {
			return persist[BulkResult]("resolve matching tables", err)
		}
		ids = got
	} else {
		seen := map[uuid.UUID]bool{}
		for _, raw := range req.IDs {
			id, err := uuid.Parse(strings.TrimSpace(raw))
			if err != nil {
				return failFields[BulkResult](CodeValidation, map[string]string{"ids": "contains an invalid id"})
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return fail[BulkResult](CodeBulkNothing)
	}
	if len(ids) > BulkMaxTables {
		return fail[BulkResult](CodeBulkTooMany)
	}

	res := BulkResult{Action: action, Total: len(ids), Results: make([]BulkItem, 0, len(ids))}
	for _, id := range ids {
		item := BulkItem{TableID: id.String(), OK: true}
		var f *httpx.Failure
		switch action {
		case BulkPause:
			r := s.Pause(ctx, businessID, id)
			if !r.IsOk() && r.Failure().Code.Identity != CodeAlreadyPaused.Identity {
				f = r.Failure()
			}
		case BulkResume:
			r := s.Resume(ctx, businessID, id)
			if !r.IsOk() && r.Failure().Code.Identity != CodeAlreadyActive.Identity {
				f = r.Failure()
			}
		case BulkDelete:
			if r := s.Delete(ctx, businessID, id); !r.IsOk() {
				f = r.Failure()
			}
		case BulkMoveArea:
			if r := s.moveArea(ctx, businessID, id, areaID); !r.IsOk() {
				f = r.Failure()
			}
		case BulkMenuGroups:
			ids := make([]string, 0, len(groupIDs))
			for _, g := range groupIDs {
				ids = append(ids, g.String())
			}
			if r := s.SetMenuGroups(ctx, businessID, id, SetMenuGroupsReq{MenuGroupIDs: ids}); !r.IsOk() {
				f = r.Failure()
			}
		}
		if f != nil {
			item.OK, item.Code = false, f.Code.Identity
			item.Message = messages.Get(messages.DefaultLocale, f.Code.MessageKey)
			res.Failed++
		} else {
			res.Succeeded++
		}
		res.Results = append(res.Results, item)
	}
	if s.audit != nil {
		_ = s.audit.Write(ctx, audit.Event{
			BusinessID: businessID.String(), Actor: audit.Actor{UserID: actor, Role: "owner"},
			Action: audit.ActionTablesBulk, Where: "web",
			Details: map[string]any{"action": action, "requested": res.Total, "succeeded": res.Succeeded, "failed": res.Failed, "all_matching": req.All},
		})
	}
	return httpx.Ok(res, CodeBulkDone)
}

// moveArea sets (or clears, when areaID is nil) a table's area without touching its other fields.
func (s *service) moveArea(ctx context.Context, businessID, id uuid.UUID, areaID *uuid.UUID) httpx.ServiceResult[TableView] {
	a := ""
	if areaID != nil {
		a = areaID.String()
	}
	return s.Update(ctx, businessID, id, UpdateTableReq{AreaID: &a})
}

// ListForBranch (GAP 3) is the staff-reachable table list for one branch: labels, areas, seats, so
// the kitchen/waiter floor views can show real table names. Tenant-scoped on business + branch. Does
// not include menuGroupIds (not needed on the floor) to avoid an N+1.
func (s *service) ListForBranch(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]TableView] {
	rows, err := s.repo.ListForBranch(ctx, businessID, branchID)
	if err != nil {
		return persist[[]TableView]("list branch tables", err)
	}
	out := make([]TableView, 0, len(rows))
	for _, t := range rows {
		out = append(out, toTableView(t))
	}
	return httpx.Ok(out, CodeTableList)
}

func (s *service) Get(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[TableView] {
	t, found, err := s.repo.Get(ctx, businessID, id)
	if err != nil {
		return persist[TableView]("get table", err)
	}
	if !found {
		return fail[TableView](CodeTableNotFound)
	}
	v := s.withQR(ctx, toTableView(t))
	// FLAG-13: include the table's current menu-group selection so the owner's editor can pre-fill.
	// A read failure here must not sink the whole detail call, so fall back to an empty (non-nil)
	// list rather than erroring.
	v.MenuGroupIDs = []string{}
	if groups, gerr := s.repo.ListMenuGroups(ctx, id); gerr == nil {
		for _, g := range groups {
			v.MenuGroupIDs = append(v.MenuGroupIDs, g.String())
		}
	}
	return httpx.Ok(v, CodeTableDetail)
}

// ============================ update / delete ============================

func (s *service) Update(ctx context.Context, businessID, id uuid.UUID, req UpdateTableReq) httpx.ServiceResult[TableView] {
	cur, found, err := s.repo.Get(ctx, businessID, id)
	if err != nil {
		return persist[TableView]("get table", err)
	}
	if !found {
		return fail[TableView](CodeTableNotFound)
	}
	if f := validateTableBasics(req.Label, req.Seats); f != nil {
		return failFields[TableView](CodeValidation, f)
	}
	label := cur.Label
	if strings.TrimSpace(req.Label) != "" {
		label = strings.TrimSpace(req.Label)
	}
	seats := cur.Seats
	if req.Seats > 0 {
		seats = req.Seats
	}
	var areaID *uuid.UUID
	if req.AreaID != nil && strings.TrimSpace(*req.AreaID) != "" {
		a, err := uuid.Parse(strings.TrimSpace(*req.AreaID))
		if err != nil {
			return failFields[TableView](CodeValidation, map[string]string{"areaId": "invalid"})
		}
		if ok, cerr := s.repo.AreaInBusiness(ctx, businessID, a); cerr != nil {
			return persist[TableView]("check area", cerr)
		} else if !ok {
			return failFields[TableView](CodeValidation, map[string]string{"areaId": "unknown area"})
		}
		areaID = &a
	}
	// FLAG-12: tag/note — a nil pointer leaves the stored value unchanged; a present pointer (incl.
	// "") overwrites, so the owner can clear a note by sending "".
	tag, note := cur.Tag, cur.Note
	if req.Tag != nil {
		tag = trimOptText(req.Tag)
	}
	if req.Note != nil {
		note = trimOptText(req.Note)
	}
	// note-2 #42. A nil pointer leaves the stored value unchanged. Slug "" CLEARS it; a non-empty slug is
	// validated + uniqueness-checked (excluding this table, so re-saving its own slug is fine).
	var slug *string
	setSlug := false
	if req.Slug != nil {
		sl, f := s.resolveSlugInput(ctx, *req.Slug, id)
		if f != nil {
			return httpx.Err[TableView](*f)
		}
		slug, setSlug = sl, true
	}
	var styleJSON *string
	if req.QRStyle != nil {
		st, fields := validateQRStyle(*req.QRStyle)
		if fields != nil {
			return failFields[TableView](CodeValidation, fields)
		}
		b, err := json.Marshal(st)
		if err != nil {
			return persist[TableView]("encode qr style", err)
		}
		js := string(b) // text, not []byte: QueryExecModeExec sends []byte as bytea, which jsonb rejects
		styleJSON = &js
	}
	t, err := s.repo.Update(ctx, db.UpdateTableParams{
		Label: label, Seats: seats, AreaID: optUUID(areaID), Tag: tag, Note: note, ID: id, BusinessID: businessID,
		SetSlug: setSlug, Slug: slug, QrStyle: styleJSON, RequireGuestName: req.RequireGuestName,
		PayTiming: normalizePayTiming(req.PayTiming),
	})
	if err != nil {
		return persist[TableView]("update table", err)
	}
	return httpx.Ok(s.withQR(ctx, toTableView(t)), CodeTableUpdated)
}

func (s *service) Delete(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[struct{}] {
	if _, found, err := s.repo.Get(ctx, businessID, id); err != nil {
		return persist[struct{}]("get table", err)
	} else if !found {
		return fail[struct{}](CodeTableNotFound)
	}
	// deactivate the QR first so a printed code stops resolving, then delete the table (cascade drops
	// tokens + scans + menu-group links).
	_ = s.repo.DeactivateTokens(ctx, id)
	if err := s.repo.Delete(ctx, businessID, id); err != nil {
		return persist[struct{}]("delete table", err)
	}
	return httpx.Ok(struct{}{}, CodeTableDeleted)
}

// ============================ pause / resume ============================

func (s *service) Pause(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[TableView] {
	t, found, err := s.repo.Get(ctx, businessID, id)
	if err != nil {
		return persist[TableView]("get table", err)
	}
	if !found {
		return fail[TableView](CodeTableNotFound)
	}
	if t.Status == StatusPaused {
		return fail[TableView](CodeAlreadyPaused)
	}
	if err := s.repo.SetStatus(ctx, businessID, id, StatusPaused); err != nil {
		return persist[TableView]("pause table", err)
	}
	t.Status = StatusPaused
	return httpx.Ok(s.withQR(ctx, toTableView(t)), CodeTablePaused)
}

func (s *service) Resume(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[TableView] {
	t, found, err := s.repo.Get(ctx, businessID, id)
	if err != nil {
		return persist[TableView]("get table", err)
	}
	if !found {
		return fail[TableView](CodeTableNotFound)
	}
	if t.Status == StatusActive {
		return fail[TableView](CodeAlreadyActive)
	}
	if err := s.repo.SetStatus(ctx, businessID, id, StatusActive); err != nil {
		return persist[TableView]("resume table", err)
	}
	t.Status = StatusActive
	return httpx.Ok(s.withQR(ctx, toTableView(t)), CodeTableResumed)
}

// ============================ menu-group assignment ============================

// SetMenuGroups replaces the set of menu groups a table shows (clear + re-insert). Invalid UUIDs in
// the list are a 422; unknown-but-valid IDs are tolerated (the guest read simply won't match them).
func (s *service) SetMenuGroups(ctx context.Context, businessID, id uuid.UUID, req SetMenuGroupsReq) httpx.ServiceResult[struct{}] {
	if _, found, err := s.repo.Get(ctx, businessID, id); err != nil {
		return persist[struct{}]("get table", err)
	} else if !found {
		return fail[struct{}](CodeTableNotFound)
	}
	ids := make([]uuid.UUID, 0, len(req.MenuGroupIDs))
	for _, raw := range req.MenuGroupIDs {
		g, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			return failFields[struct{}](CodeValidation, map[string]string{"menuGroupIds": "contains an invalid id"})
		}
		if ok, cerr := s.repo.MenuGroupInBusiness(ctx, businessID, g); cerr != nil {
			return persist[struct{}]("check menu group", cerr)
		} else if !ok {
			return failFields[struct{}](CodeValidation, map[string]string{"menuGroupIds": "contains an unknown menu group"})
		}
		ids = append(ids, g)
	}
	if err := s.repo.ClearMenuGroups(ctx, id); err != nil {
		return persist[struct{}]("clear menu groups", err)
	}
	for _, g := range ids {
		if err := s.repo.AssignMenuGroup(ctx, g, id); err != nil {
			return persist[struct{}]("assign menu group", err)
		}
	}
	return httpx.Ok(struct{}{}, CodeMenuGroupsSet)
}

// ============================ QR ============================

// QR returns the table's QR short-link, minting a token if one is somehow missing.
func (s *service) QR(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[QRView] {
	t, found, err := s.repo.Get(ctx, businessID, id)
	if err != nil {
		return persist[QRView]("get table", err)
	}
	if !found {
		return fail[QRView](CodeTableNotFound)
	}
	tok, has, err := s.repo.GetActiveToken(ctx, id)
	if err != nil {
		return persist[QRView]("get token", err)
	}
	token := ""
	if has {
		token = tok.Token
	} else {
		token = newToken()
		if err := s.repo.CreateToken(ctx, token, id, t.BranchID, businessID); err != nil {
			return persist[QRView]("mint token", err)
		}
	}
	code := token
	if t.Slug != nil && *t.Slug != "" {
		code = *t.Slug // the readable link, when the owner set one
	}
	return httpx.Ok(QRView{
		TableID: id.String(), Label: t.Label, Token: token, Slug: t.Slug, URL: s.guestBase + "/m/" + code,
	}, CodeQR)
}

// ============================ scans ============================

func (s *service) ScansToday(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[ScanCountView] {
	if _, found, err := s.repo.Get(ctx, businessID, id); err != nil {
		return persist[ScanCountView]("get table", err)
	} else if !found {
		return fail[ScanCountView](CodeTableNotFound)
	}
	since := startOfDay(s.now())
	n, err := s.repo.CountScansSince(ctx, id, since)
	if err != nil {
		return persist[ScanCountView]("count scans", err)
	}
	return httpx.Ok(ScanCountView{TableID: id.String(), Since: iso(since), Count: n}, CodeScanCount)
}

// RecordScan resolves a guest's QR token and records a scan. An unknown/inactive token is a silent
// no-op success — we never reveal which tokens exist (no table enumeration), mirroring the guest
// token-resolution 403 convention elsewhere but here the public hit just acks.
func (s *service) RecordScan(ctx context.Context, token, userAgent string) httpx.ServiceResult[struct{}] {
	tok, found, err := s.repo.ResolveToken(ctx, strings.TrimSpace(token))
	if err != nil {
		return persist[struct{}]("resolve token", err)
	}
	if !found {
		// Not a QR code — it may be a table's custom link (slug), which identifies the table the same way.
		row, ok, serr := s.repo.ResolveSlug(ctx, strings.TrimSpace(token))
		if serr != nil {
			return persist[struct{}]("resolve slug", serr)
		}
		if !ok {
			return httpx.Ok(struct{}{}, CodeScanRecorded) // unknown code — nothing to record, no leak
		}
		if err := s.repo.RecordScan(ctx, row.BusinessID, row.BranchID, row.ID, uaClass(userAgent)); err != nil {
			return persist[struct{}]("record scan", err)
		}
		return httpx.Ok(struct{}{}, CodeScanRecorded)
	}
	if err := s.repo.RecordScan(ctx, tok.BusinessID, tok.BranchID, tok.TableID, uaClass(userAgent)); err != nil {
		return persist[struct{}]("record scan", err)
	}
	return httpx.Ok(struct{}{}, CodeScanRecorded)
}

// ============================ helpers ============================

// startOfDay truncates to midnight UTC (the "today" window for scan counts).
func startOfDay(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// tokenLen is the length of a table code. 10 chars over a 54-symbol unambiguous alphabet is ~57.5
// bits of entropy — still far too large to guess or enumerate (a scan is rate-limited and only ever
// reveals a public menu), while keeping the printed QR URL short (`getservd.io/m/<code>`). The old
// `t_`+16 form (18 chars) was shortened per the go-live decision to make the on-table URL as short as
// possible with NO `t_` prefix and NO `/t/` path segment.
const tokenLen = 10

// newToken mints an opaque, URL-safe table code baked into the QR (RFC §5a.i — the code is the only
// guest identity; it must be unguessable). No prefix: the code stands alone in `<guestBase>/m/<code>`.
// The alphabet omits look-alikes (0/O, 1/l/I) so a code read off a printed sticker is unambiguous.
func newToken() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, tokenLen)
	_, _ = rand.Read(b)
	out := make([]byte, tokenLen)
	for i := range b {
		out[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(out)
}

// payTimingOrDefault validates a create-time pay_timing, defaulting to "after" (pay after service).
// Sprint 019 S1.
func payTimingOrDefault(in *string) string {
	if in != nil && *in == "before" {
		return "before"
	}
	return "after"
}

// normalizePayTiming validates an update-time pay_timing: nil ⇒ unchanged; otherwise coerced to a
// valid value ("before" stays, anything else ⇒ "after").
func normalizePayTiming(in *string) *string {
	if in == nil {
		return nil
	}
	v := "after"
	if *in == "before" {
		v = "before"
	}
	return &v
}

// Limits (QA TB-04..07): a label has to fit a QR card / waiter screen, and seats must be a believable number.
const (
	maxTableLabelRunes = 60
	maxTableSeats      = 500
)

// validateTableBasics returns the field errors for a table label + seat count ("" label / 0 seats mean
// "leave it / use the default" and pass; negative or absurd values do not).
func validateTableBasics(label string, seats int32) map[string]string {
	f := map[string]string{}
	if utf8.RuneCountInString(strings.TrimSpace(label)) > maxTableLabelRunes {
		f["label"] = fmt.Sprintf("must be at most %d characters", maxTableLabelRunes)
	}
	if seats < 0 || seats > maxTableSeats {
		f["seats"] = fmt.Sprintf("must be between 1 and %d", maxTableSeats)
	}
	if len(f) == 0 {
		return nil
	}
	return f
}

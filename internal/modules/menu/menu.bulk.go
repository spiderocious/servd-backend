package menu

import (
	"context"
	"strings"

	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/google/uuid"
)

// Bulk actions over many dishes (POST /owner/item-bulk) and many menus (POST /owner/menu-group-bulk).
// Same shape as the tables bulk endpoint (C-02): one request, a per-row result, failed rows listed so the
// owner UI keeps them selected, one audit entry per batch. Every row goes through the same tenant-scoped
// single-row path the one-at-a-time endpoints use, so a bulk action can never do what a single one can't.

// Dish bulk actions.
const (
	ItemBulkDuplicate    = "duplicate"     // copy each dish into the same menu, named "<name> (copy)"
	ItemBulkStatus       = "status"        // payload.status: available | sold_out | hidden
	ItemBulkMoveCategory = "move-category" // payload.categoryId: a category of the dish's own menu
	ItemBulkDelete       = "delete"
)

// Menu (group) bulk actions.
const (
	GroupBulkPublish   = "publish"   // turn live
	GroupBulkUnpublish = "unpublish" // turn off
	GroupBulkDelete    = "delete"
)

// BulkMax caps one bulk request (matches the tables bulk cap).
const BulkMax = 500

// ItemBulkPayload is the dish action's argument.
type ItemBulkPayload struct {
	Status     string `json:"status"`
	CategoryID string `json:"categoryId"`
}

// ItemBulkReq is one dish bulk request.
type ItemBulkReq struct {
	Action  string          `json:"action"`
	IDs     []string        `json:"ids"`
	Payload ItemBulkPayload `json:"payload"`
}

// GroupBulkReq is one menu bulk request.
type GroupBulkReq struct {
	Action string   `json:"action"`
	IDs    []string `json:"ids"`
}

// BulkItem is the outcome for one row (a dish or a menu).
type BulkItem struct {
	ID      string `json:"id"`
	OK      bool   `json:"ok"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// BulkResult is the whole batch's outcome.
type BulkResult struct {
	Action    string     `json:"action"`
	Total     int        `json:"total"`
	Succeeded int        `json:"succeeded"`
	Failed    int        `json:"failed"`
	Results   []BulkItem `json:"results"`
}

// WithAudit wires the audit writer (composition root). Without it bulk actions still run, unaudited.
func (s *service) WithAudit(a audit.Writer) *service { s.audit = a; return s }

// bulkIDs parses + de-duplicates the requested ids and applies the empty / too-many guards.
func bulkIDs(raw []string) ([]uuid.UUID, *httpx.Failure) {
	seen := map[uuid.UUID]bool{}
	ids := make([]uuid.UUID, 0, len(raw))
	for _, r := range raw {
		id, err := uuid.Parse(strings.TrimSpace(r))
		if err != nil {
			f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{"ids": "contains an invalid id"})
			return nil, &f
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		f := httpx.NewFailure(CodeBulkNothing)
		return nil, &f
	}
	if len(ids) > BulkMax {
		f := httpx.NewFailure(CodeBulkTooMany)
		return nil, &f
	}
	return ids, nil
}

func (r *BulkResult) record(id uuid.UUID, f *httpx.Failure) {
	item := BulkItem{ID: id.String(), OK: f == nil}
	if f != nil {
		item.Code = f.Code.Identity
		item.Message = messages.Get(messages.DefaultLocale, f.Code.MessageKey)
		r.Failed++
	} else {
		r.Succeeded++
	}
	r.Results = append(r.Results, item)
}

func failureOf[T any](res httpx.ServiceResult[T]) *httpx.Failure {
	if res.IsOk() {
		return nil
	}
	return res.Failure()
}

// itemRowToInput rebuilds the full ItemInput from a stored dish (the update path replaces the whole row).
func itemRowToInput(it ItemRow) ItemInput {
	in := ItemInput{
		CategoryID: it.CategoryID.String(), Name: it.Name, Tag: it.Tag, Description: it.Description,
		PhotoURL: it.PhotoUrl, PrepMinutes: it.PrepMinutes, Popular: it.Popular, Status: it.Status,
		BasePriceMinor: it.BasePriceMinor, SortOrder: it.SortOrder,
	}
	if it.VariationSetID.Valid {
		v := uuid.UUID(it.VariationSetID.Bytes).String()
		in.VariationSetID = &v
	}
	if it.SideSetID.Valid {
		v := uuid.UUID(it.SideSetID.Bytes).String()
		in.SideSetID = &v
	}
	return in
}

// groupRowToInput rebuilds the full GroupInput from a stored menu.
func groupRowToInput(g MenuGroupRow) GroupInput {
	in := GroupInput{Name: g.Name, Color: g.Color, ZOrder: g.ZOrder, Schedule: g.Schedule}
	if g.BranchID.Valid {
		b := uuid.UUID(g.BranchID.Bytes).String()
		in.BranchID = &b
	}
	return in
}

// ItemsBulk runs one action over many dishes.
func (s *service) ItemsBulk(ctx context.Context, businessID uuid.UUID, actor string, req ItemBulkReq) httpx.ServiceResult[BulkResult] {
	action := strings.TrimSpace(req.Action)
	status := strings.TrimSpace(req.Payload.Status)
	switch action {
	case ItemBulkDuplicate, ItemBulkDelete:
	case ItemBulkStatus:
		switch status {
		case "available", "sold_out", "hidden":
		default:
			return failFields[BulkResult](CodeValidation, map[string]string{"status": "must be available, sold_out or hidden"})
		}
	case ItemBulkMoveCategory:
		if _, ok := parseID(req.Payload.CategoryID); !ok {
			return failFields[BulkResult](CodeValidation, map[string]string{"categoryId": "a valid categoryId is required"})
		}
	default:
		return fail[BulkResult](CodeBulkBadAction)
	}
	ids, bad := bulkIDs(req.IDs)
	if bad != nil {
		return httpx.Err[BulkResult](*bad)
	}

	res := BulkResult{Action: action, Total: len(ids), Results: make([]BulkItem, 0, len(ids))}
	for _, id := range ids {
		res.record(id, s.itemBulkOne(ctx, businessID, id, action, status, req.Payload.CategoryID))
	}
	s.auditBulk(ctx, businessID, actor, audit.ActionMenuItemsBulk, action, res)
	return httpx.Ok(res, CodeBulkDone)
}

func (s *service) itemBulkOne(ctx context.Context, businessID, id uuid.UUID, action, status, categoryID string) *httpx.Failure {
	if action == ItemBulkDelete {
		return failureOf(s.DeleteItem(ctx, businessID, id))
	}
	cur, found, err := s.repo.GetItem(ctx, businessID, id)
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("get item: " + err.Error())
		return &f
	}
	if !found {
		f := httpx.NewFailure(CodeItemNotFound)
		return &f
	}
	in := itemRowToInput(cur)
	switch action {
	case ItemBulkDuplicate:
		in.Name = cur.Name + " (copy)"
		return failureOf(s.CreateItem(ctx, businessID, cur.MenuGroupID, in))
	case ItemBulkStatus:
		if cur.Status == status {
			return nil // already there: not a failure
		}
		in.Status = status
	case ItemBulkMoveCategory:
		if cur.CategoryID.String() == strings.TrimSpace(categoryID) {
			return nil
		}
		in.CategoryID = strings.TrimSpace(categoryID)
	}
	// UpdateItem re-validates and refuses a category from another menu (checkItemRefs).
	return failureOf(s.UpdateItem(ctx, businessID, id, in))
}

// GroupsBulk runs one action over many menus.
func (s *service) GroupsBulk(ctx context.Context, businessID uuid.UUID, actor string, req GroupBulkReq) httpx.ServiceResult[BulkResult] {
	action := strings.TrimSpace(req.Action)
	switch action {
	case GroupBulkPublish, GroupBulkUnpublish, GroupBulkDelete:
	default:
		return fail[BulkResult](CodeBulkBadAction)
	}
	ids, bad := bulkIDs(req.IDs)
	if bad != nil {
		return httpx.Err[BulkResult](*bad)
	}

	res := BulkResult{Action: action, Total: len(ids), Results: make([]BulkItem, 0, len(ids))}
	for _, id := range ids {
		res.record(id, s.groupBulkOne(ctx, businessID, id, action))
	}
	s.auditBulk(ctx, businessID, actor, audit.ActionMenuGroupsBulk, action, res)
	return httpx.Ok(res, CodeBulkDone)
}

func (s *service) groupBulkOne(ctx context.Context, businessID, id uuid.UUID, action string) *httpx.Failure {
	if action == GroupBulkDelete {
		return failureOf(s.DeleteGroup(ctx, businessID, id))
	}
	g, f := s.requireGroup(ctx, businessID, id)
	if f != nil {
		return f
	}
	live := action == GroupBulkPublish
	if g.Live == live {
		return nil
	}
	in := groupRowToInput(g)
	in.Live = &live
	return failureOf(s.UpdateGroup(ctx, businessID, id, in))
}

func (s *service) auditBulk(ctx context.Context, businessID uuid.UUID, actor, auditAction, action string, res BulkResult) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Write(ctx, audit.Event{
		BusinessID: businessID.String(), Actor: audit.Actor{UserID: actor, Role: "owner"},
		Action: auditAction, Where: "web",
		Details: map[string]any{"action": action, "requested": res.Total, "succeeded": res.Succeeded, "failed": res.Failed},
	})
}

package table

import (
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"strconv"
	"strings"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type controller struct {
	svc       controllerService
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

// PrincipalFunc pulls (businessID, branchScope, userID) off the gin context.
type PrincipalFunc func(c *gin.Context) (businessID, branchScope, userID string, ok bool)

func newController(svc controllerService, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, ru: ru, principal: pf}
}

func (ct *controller) biz(c *gin.Context) (uuid.UUID, bool) {
	bizS, _, _, authed := ct.principal(c)
	if !authed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, false
	}
	b, err := uuid.Parse(bizS)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, false
	}
	return b, true
}

func (ct *controller) idParam(c *gin.Context, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		ct.ru.FailCode(c, codes.ReqValidation)
		return uuid.UUID{}, false
	}
	return id, true
}

func (ct *controller) bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return false
	}
	return true
}

func (ct *controller) create(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req CreateTableReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Create(c.Request.Context(), biz, req))
}

func (ct *controller) list(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	// Optional owner filters (note-2 #30): ?status=active|paused|inactive, ?area=<uuid>. An absent or
	// unrecognised value is treated as "no filter on that dimension" — lenient, never an error, mirroring
	// the order board's ?from/?to handling.
	f := tableFilter(c)
	// Numbered paging (C-02): ?page=N&pageSize=10|25|50 → {tables,total,page,pageSize}. Without ?page the
	// legacy bare array is returned (other screens read the whole list).
	if pg := strings.TrimSpace(c.Query("page")); pg != "" {
		page, _ := strconv.Atoi(pg)
		size, _ := strconv.Atoi(c.Query("pageSize"))
		httpx.Result(ct.ru, c, ct.svc.ListPage(c.Request.Context(), biz, f, int32(page), int32(size)))
		return
	}
	httpx.Result(ct.ru, c, ct.svc.List(c.Request.Context(), biz, f))
}

// bulk runs one bulk action over many tables with per-table results (C-02).
func (ct *controller) bulk(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req BulkReq
	if !ct.bindJSON(c, &req) {
		return
	}
	// Sprint 022: each bulk action has its own permission.
	if perm, known := bulkActionPerm[req.Action]; known && !cosmos.Allowed(c, perm) {
		cosmos.Refuse(c, perm)
		return
	}
	_, _, user, _ := ct.principal(c)
	httpx.Result(ct.ru, c, ct.svc.Bulk(c.Request.Context(), biz, user, req))
}

// tableFilter reads the optional ?status / ?area query params into a TableListFilter. Only the known
// status values pass; any other status or an unparseable area UUID yields no filter on that side.
func tableFilter(c *gin.Context) TableListFilter {
	var f TableListFilter
	switch s := strings.TrimSpace(c.Query("status")); s {
	case StatusActive, StatusPaused, StatusInactive:
		f.Status = &s
	}
	if a := strings.TrimSpace(c.Query("area")); a != "" {
		if id, err := uuid.Parse(a); err == nil {
			f.AreaID = &id
		}
	}
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		f.Search = &q
	}
	return f
}

func (ct *controller) listForBranch(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	branchID, ok := ct.idParam(c, "branchId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListForBranch(c.Request.Context(), biz, branchID))
}

func (ct *controller) get(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Get(c.Request.Context(), biz, id))
}

func (ct *controller) update(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	var req UpdateTableReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Update(c.Request.Context(), biz, id, req))
}

func (ct *controller) del(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Delete(c.Request.Context(), biz, id))
}

func (ct *controller) pause(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Pause(c.Request.Context(), biz, id))
}

func (ct *controller) resume(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Resume(c.Request.Context(), biz, id))
}

func (ct *controller) setMenuGroups(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	var req SetMenuGroupsReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetMenuGroups(c.Request.Context(), biz, id, req))
}

func (ct *controller) qr(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.QR(c.Request.Context(), biz, id))
}

func (ct *controller) scans(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ScansToday(c.Request.Context(), biz, id))
}

// recordScan is the PUBLIC guest hit when a QR is opened (no auth; the token is in the path).
func (ct *controller) recordScan(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.RecordScan(c.Request.Context(), c.Param("token"), c.Request.UserAgent()))
}

// slugCheck is GET /owner/table-slug-check?slug=&exclude=<tableId> — the live availability tick next to
// the table-link field. `exclude` lets a table keep its own slug.
func (ct *controller) slugCheck(c *gin.Context) {
	if _, ok := ct.biz(c); !ok {
		return
	}
	var exclude *uuid.UUID
	if raw := strings.TrimSpace(c.Query("exclude")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			ct.ru.FailCode(c, codes.ReqValidation)
			return
		}
		exclude = &id
	}
	httpx.Result(ct.ru, c, ct.svc.CheckSlug(c.Request.Context(), c.Query("slug"), exclude))
}

// bulkActionPerm maps a bulk action to the permission that allows it.
var bulkActionPerm = map[string]catalogue.Perm{
	BulkPause:      catalogue.PermTableBulkPause,
	BulkResume:     catalogue.PermTableBulkResume,
	BulkDelete:     catalogue.PermTableBulkDelete,
	BulkMoveArea:   catalogue.PermTableBulkMoveArea,
	BulkMenuGroups: catalogue.PermTableBulkMenuGroups,
}

package business

import (
	"io"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"strconv"
	"time"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/exportjob"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
)

// controller is the HTTP boundary (RFC §2d). It parses + validates, reads the tenant id from the
// principal the identity middleware stashed, calls the service, and renders the ServiceResult.
// It never contains business logic. The principal accessor is injected so this module does not
// import the identity package (avoids a cycle: identity may later want a business seam).
type controller struct {
	svc       *service
	export    *exportjob.Service // shared async-export engine; business is the "audit" producer
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

// PrincipalFunc pulls the authenticated tenant (business id + user id) off the gin context. The
// composition root wires this to identity.CurrentPrincipal, so the business module stays
// decoupled from the identity package.
type PrincipalFunc func(c *gin.Context) (businessID, userID string, ok bool)

func newController(svc *service, export *exportjob.Service, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, export: export, ru: ru, principal: pf}
}

// biz reads the tenant business id from the principal; aborts with 401 when absent.
func (ct *controller) biz(c *gin.Context) (string, bool) {
	bizID, _, ok := ct.principal(c)
	if !ok || bizID == "" {
		ct.ru.FailCode(c, codes.Unauthorized)
		return "", false
	}
	return bizID, true
}

func (ct *controller) bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return false
	}
	return true
}

// --- profile ---

func (ct *controller) getProfile(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.GetBusiness(c.Request.Context(), id))
}

func (ct *controller) updateProfile(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	var in ProfileInput
	if !ct.bindJSON(c, &in) {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.UpdateProfile(c.Request.Context(), id, in, func(p catalogue.Perm) (httpx.Failure, bool) {
		if cosmos.Allowed(c, p) {
			return httpx.Failure{}, true
		}
		_, dec, _ := cosmos.Decide(c, p)
		return httpx.NewFailure(dec.Code), false
	}))
}

// deleteAccount soft-deletes the restaurant account (gap c, danger zone). Owner-gated at the route;
// the confirm-by-name check is in the service. Body: {confirmName, reason?}.
func (ct *controller) deleteAccount(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	var in DeleteAccountInput
	if !ct.bindJSON(c, &in) {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.DeleteAccount(c.Request.Context(), id, in))
}

// --- audit log (#14) ---

// listAudit serves GET /owner/audit?action=&since=&limit= — the owner's own audit events. The
// business id comes from the token (never a query param), so an owner can only read their own log.
func (ct *controller) listAudit(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	id, _ := parseID(bizID)
	q := AuditQuery{Action: c.Query("action")}
	if v := c.Query("limit"); v != "" {
		q.Limit, _ = strconv.ParseInt(v, 10, 64)
	}
	if v := c.Query("since"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			q.Since = t
		}
	}
	httpx.Result(ct.ru, c, ct.svc.ListAudit(c.Request.Context(), id, q))
}

// --- audit-log PDF export (note-01 #11) via the shared export engine ---

// bizUser resolves tenant + requesting user (export jobs record who asked).
func (ct *controller) bizUser(c *gin.Context) (bizID, userID string, ok bool) {
	b, u, authed := ct.principal(c)
	if !authed || b == "" || u == "" {
		ct.ru.FailCode(c, codes.Unauthorized)
		return "", "", false
	}
	return b, u, true
}

// requestAuditExport enqueues a PDF export of the audit log (same filters as listAudit) via the shared
// engine. Returns 202 with the job; poll …/audit/exports/:id for the download URL.
func (ct *controller) requestAuditExport(c *gin.Context) {
	if ct.export == nil {
		ct.ru.FailCode(c, exportjob.CodeUnavailable)
		return
	}
	bizS, userS, ok := ct.bizUser(c)
	if !ok {
		return
	}
	biz, bizOK := parseID(bizS)
	user, userOK := parseID(userS)
	if !bizOK || !userOK {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	limit, _ := strconv.ParseInt(c.Query("limit"), 10, 64)
	params := EncodeParams(c.Query("action"), c.Query("since"), limit)
	httpx.Result(ct.ru, c, ct.export.RequestExport(c.Request.Context(), biz, user, ProducerKey, AuditExportKind(), params))
}

// getAuditExport polls one audit-export job (tenant-scoped).
func (ct *controller) getAuditExport(c *gin.Context) {
	if ct.export == nil {
		ct.ru.FailCode(c, exportjob.CodeUnavailable)
		return
	}
	bizS, ok := ct.biz(c)
	if !ok {
		return
	}
	biz, parsed := parseID(bizS)
	if !parsed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	httpx.Result(ct.ru, c, ct.export.GetExport(c.Request.Context(), biz, c.Param("id")))
}

// cancelAuditExport aborts a queued/processing audit export (tenant-scoped, idempotent).
func (ct *controller) cancelAuditExport(c *gin.Context) {
	if ct.export == nil {
		ct.ru.FailCode(c, exportjob.CodeUnavailable)
		return
	}
	bizS, ok := ct.biz(c)
	if !ok {
		return
	}
	biz, parsed := parseID(bizS)
	if !parsed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	httpx.Result(ct.ru, c, ct.export.CancelExport(c.Request.Context(), biz, c.Param("id")))
}

// listAuditExports returns the business's recent audit exports (?limit=1–50, default 20).
func (ct *controller) listAuditExports(c *gin.Context) {
	if ct.export == nil {
		ct.ru.FailCode(c, exportjob.CodeUnavailable)
		return
	}
	bizS, ok := ct.biz(c)
	if !ok {
		return
	}
	biz, parsed := parseID(bizS)
	if !parsed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	httpx.Result(ct.ru, c, ct.export.ListExports(c.Request.Context(), biz, ProducerKey, limit))
}

// --- onboarding / setup-progress (#28) ---

func (ct *controller) getOnboarding(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.GetOnboarding(c.Request.Context(), id))
}

func (ct *controller) dismissOnboarding(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.DismissOnboarding(c.Request.Context(), id))
}

// --- branches ---

func (ct *controller) listBranches(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.ListBranches(c.Request.Context(), id))
}

func (ct *controller) createBranch(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	var in BranchInput
	if !ct.bindJSON(c, &in) {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.CreateBranch(c.Request.Context(), id, in))
}

func (ct *controller) updateBranch(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	branchID, parsed := parseID(c.Param("branchId"))
	if !parsed {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	var in BranchInput
	if !ct.bindJSON(c, &in) {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.UpdateBranch(c.Request.Context(), id, branchID, in))
}

// --- areas ---

func (ct *controller) listAreas(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	branchID, parsed := parseID(c.Param("branchId"))
	if !parsed {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.ListAreas(c.Request.Context(), id, branchID))
}

func (ct *controller) createArea(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	var in AreaInput
	if !ct.bindJSON(c, &in) {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.CreateArea(c.Request.Context(), id, in))
}

// --- devices ---

func (ct *controller) listDevices(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	branchID, parsed := parseID(c.Param("branchId"))
	if !parsed {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.ListDevices(c.Request.Context(), id, branchID))
}

func (ct *controller) createDevice(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	var in DeviceInput
	if !ct.bindJSON(c, &in) {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.CreateDevice(c.Request.Context(), id, in))
}

func (ct *controller) setDeviceLocked(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	deviceID, parsed := parseID(c.Param("deviceId"))
	if !parsed {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	var in DeviceLockInput
	if !ct.bindJSON(c, &in) {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.SetDeviceLocked(c.Request.Context(), id, deviceID, in.Locked))
}

// --- settings ---

func (ct *controller) getSettings(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.GetSettings(c.Request.Context(), id))
}

func (ct *controller) updateSettings(c *gin.Context) {
	bizID, ok := ct.biz(c)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 256*1024))
	if err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	id, _ := parseID(bizID)
	httpx.Result(ct.ru, c, ct.svc.UpdateSettings(c.Request.Context(), id, raw, func(p catalogue.Perm) (httpx.Failure, bool) {
		if cosmos.Allowed(c, p) {
			return httpx.Failure{}, true
		}
		_, dec, _ := cosmos.Decide(c, p)
		return httpx.NewFailure(dec.Code), false
	}))
}

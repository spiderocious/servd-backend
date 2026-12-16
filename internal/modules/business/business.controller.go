package business

import (
	"io"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
)

// controller is the HTTP boundary (RFC §2d). It parses + validates, reads the tenant id from the
// principal the identity middleware stashed, calls the service, and renders the ServiceResult.
// It never contains business logic. The principal accessor is injected so this module does not
// import the identity package (avoids a cycle: identity may later want a business seam).
type controller struct {
	svc       *service
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

// PrincipalFunc pulls the authenticated tenant (business id + user id) off the gin context. The
// composition root wires this to identity.CurrentPrincipal, so the business module stays
// decoupled from the identity package.
type PrincipalFunc func(c *gin.Context) (businessID, userID string, ok bool)

func newController(svc *service, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, ru: ru, principal: pf}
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
	httpx.Result(ct.ru, c, ct.svc.UpdateProfile(c.Request.Context(), id, in))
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
	httpx.Result(ct.ru, c, ct.svc.UpdateSettings(c.Request.Context(), id, raw))
}

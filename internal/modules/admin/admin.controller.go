package admin

import (
	"strconv"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type controller struct {
	svc controllerService
	ru  *httpx.ResponseUtil
}

func newController(svc controllerService, ru *httpx.ResponseUtil) *controller {
	return &controller{svc: svc, ru: ru}
}

func (ct *controller) bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return false
	}
	return true
}

func (ct *controller) idParam(c *gin.Context, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		ct.ru.FailCode(c, codes.ReqValidation)
		return uuid.UUID{}, false
	}
	return id, true
}

// principal is guaranteed present by the Authenticator middleware on gated routes.
func (ct *controller) principal(c *gin.Context) (Principal, bool) {
	p, ok := CurrentAdmin(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return Principal{}, false
	}
	return p, true
}

// --- auth (public) ---

func (ct *controller) loginStart(c *gin.Context) {
	var req LoginStartReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RequestOTP(c.Request.Context(), req))
}

func (ct *controller) loginVerify(c *gin.Context) {
	var req LoginVerifyReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.VerifyOTP(c.Request.Context(), req))
}

func (ct *controller) me(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Me(c.Request.Context(), p))
}

// --- config / providers ---

func (ct *controller) listConfig(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.ListConfig(c.Request.Context()))
}

func (ct *controller) setConfig(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	var req SetFlagReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetConfig(c.Request.Context(), p, req))
}

func (ct *controller) listProviders(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.ListProviders(c.Request.Context()))
}

func (ct *controller) switchProvider(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	var req SwitchProviderReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SwitchProvider(c.Request.Context(), p, req))
}

// --- businesses ---

func (ct *controller) listBusinesses(c *gin.Context) {
	page, _ := strconv.Atoi(c.Query("page"))
	size, _ := strconv.Atoi(c.Query("size"))
	httpx.Result(ct.ru, c, ct.svc.ListBusinesses(c.Request.Context(), ListBusinessesQuery{
		Search: c.Query("search"), Status: c.Query("status"), Page: page, Size: size,
	}))
}

func (ct *controller) getBusiness(c *gin.Context) {
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GetBusiness(c.Request.Context(), id))
}

func (ct *controller) suspendBusiness(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	var req SuspendReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SuspendBusiness(c.Request.Context(), p, id, req))
}

func (ct *controller) reactivateBusiness(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ReactivateBusiness(c.Request.Context(), p, id))
}

// --- money ops ---

func (ct *controller) issueRefund(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	var req AdminRefundReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.IssueRefund(c.Request.Context(), p, req))
}

func (ct *controller) retryPayout(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	var req AdminPayoutRetryReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RetryPayout(c.Request.Context(), p, req))
}

// --- dashboards / trace / audit ---

func (ct *controller) dashboard(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.Dashboard(c.Request.Context()))
}

func (ct *controller) listCodes(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.ListCodes(c.Request.Context()))
}

func (ct *controller) traceCode(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.TraceCode(c.Request.Context(), c.Param("code")))
}

func (ct *controller) listAudit(c *gin.Context) {
	limit, _ := strconv.ParseInt(c.Query("limit"), 10, 64)
	httpx.Result(ct.ru, c, ct.svc.ListAudit(c.Request.Context(), AuditQuery{
		BusinessID: c.Query("businessId"), Action: c.Query("action"), Limit: limit,
	}))
}

// --- operators ---

func (ct *controller) listAdmins(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.ListAdmins(c.Request.Context()))
}

func (ct *controller) createAdmin(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	var req CreateAdminReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateAdmin(c.Request.Context(), p, req))
}

func (ct *controller) updateAdmin(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	var req UpdateAdminReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.UpdateAdmin(c.Request.Context(), p, id, req))
}

func (ct *controller) listRoles(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.ListRoles(c.Request.Context()))
}

func (ct *controller) createRole(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	var in OperatorRoleInput
	if !ct.bindJSON(c, &in) {
		return
	}
	in.Actor = &p
	httpx.Result(ct.ru, c, ct.svc.CreateRole(c.Request.Context(), in))
}

func (ct *controller) updateRole(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	var in OperatorRoleInput
	if !ct.bindJSON(c, &in) {
		return
	}
	in.Actor = &p
	httpx.Result(ct.ru, c, ct.svc.UpdateRole(c.Request.Context(), c.Param("key"), in))
}

func (ct *controller) resetRole(c *gin.Context) {
	p, ok := ct.principal(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ResetRole(c.Request.Context(), c.Param("key"), &p))
}

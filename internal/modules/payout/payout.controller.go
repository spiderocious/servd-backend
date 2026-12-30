package payout

import (
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type controller struct {
	svc       controllerService
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
	sessionID func(c *gin.Context) string
}

// PrincipalFunc pulls (businessID, branchScope, userID) off the gin context.
type PrincipalFunc func(c *gin.Context) (businessID, branchScope, userID string, ok bool)

func newController(svc controllerService, ru *httpx.ResponseUtil, pf PrincipalFunc, sid func(c *gin.Context) string) *controller {
	if sid == nil {
		sid = func(*gin.Context) string { return "" }
	}
	return &controller{svc: svc, ru: ru, principal: pf, sessionID: sid}
}

// bizUser returns both the business and the acting user (the user is the approver for approve/reject).
func (ct *controller) bizUser(c *gin.Context) (uuid.UUID, uuid.UUID, bool) {
	bizS, _, userS, authed := ct.principal(c)
	if !authed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, uuid.UUID{}, false
	}
	b, err := uuid.Parse(bizS)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, uuid.UUID{}, false
	}
	u, _ := uuid.Parse(userS) // user may be empty for non-user principals; zero uuid is acceptable
	return b, u, true
}

func (ct *controller) biz(c *gin.Context) (uuid.UUID, bool) {
	b, _, ok := ct.bizUser(c)
	return b, ok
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

func (ct *controller) addAccount(c *gin.Context) {
	biz, user, ok := ct.bizUser(c)
	if !ok {
		return
	}
	var req AddAccountReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.StartAddAccount(c.Request.Context(), biz, user, req))
}

func (ct *controller) confirmAccount(c *gin.Context) {
	biz, user, ok := ct.bizUser(c)
	if !ok {
		return
	}
	var req ConfirmAccountReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ConfirmAddAccount(c.Request.Context(), biz, user, req))
}

func (ct *controller) resendAccountOTP(c *gin.Context) {
	biz, user, ok := ct.bizUser(c)
	if !ok {
		return
	}
	var req ResendAccountReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ResendAddAccountOTP(c.Request.Context(), biz, user, req))
}

func (ct *controller) listAccounts(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListAccounts(c.Request.Context(), biz))
}

func (ct *controller) setDefaultAccount(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetDefaultAccount(c.Request.Context(), biz, id))
}

func (ct *controller) resolve(c *gin.Context) {
	if _, ok := ct.biz(c); !ok {
		return
	}
	var req ResolveReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Resolve(c.Request.Context(), req))
}

func (ct *controller) banks(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.Banks(c.Request.Context()))
}

func (ct *controller) balance(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Balance(c.Request.Context(), biz))
}

func (ct *controller) request(c *gin.Context) {
	biz, user, ok := ct.bizUser(c)
	if !ok {
		return
	}
	var req RequestReq
	if !ct.bindJSON(c, &req) {
		return
	}
	req.RequestedBy = &user
	res := ct.svc.Request(c.Request.Context(), biz, req)
	if !res.IsOk() {
		httpx.Result(ct.ru, c, res)
		return
	}
	// This route is owner-only and already behind a fresh PIN reference: the owner who asks IS the approver, so
	// their own request is approved in the same step (a manager's request, via /staff/payout-requests, is not).
	if pid, err := uuid.Parse(res.Value().ID); err == nil {
		if ap := ct.svc.ApprovePayout(c.Request.Context(), biz, pid, user); ap.IsOk() {
			ap2 := ap.Value()
			ap2.Note, ap2.RequestedBy, ap2.Reference = res.Value().Note, res.Value().RequestedBy, res.Value().Reference
			httpx.Result(ct.ru, c, httpx.Ok(ap2, CodePayoutRequested))
			return
		}
	}
	httpx.Result(ct.ru, c, res)
}

// requestAsManager is the staff-audience request (POST /staff/payout-requests).
func (ct *controller) requestAsManager(c *gin.Context) {
	biz, user, ok := ct.bizUser(c)
	if !ok {
		return
	}
	var req RequestReq
	if !ct.bindJSON(c, &req) {
		return
	}
	req.RequestedBy = &user
	httpx.Result(ct.ru, c, ct.svc.RequestAsManager(c.Request.Context(), biz, req))
}

func (ct *controller) approve(c *gin.Context) {
	biz, user, ok := ct.bizUser(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ApprovePayout(c.Request.Context(), biz, id, user))
}

func (ct *controller) reject(c *gin.Context) {
	biz, user, ok := ct.bizUser(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	var req RejectReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RejectPayout(c.Request.Context(), biz, id, user, req))
}

func (ct *controller) listPayouts(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListPayouts(c.Request.Context(), biz))
}

func (ct *controller) getPayout(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GetPayout(c.Request.Context(), biz, id))
}

func (ct *controller) pinStatus(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.PinStatus(c.Request.Context(), biz))
}

func (ct *controller) setPin(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req SetPinReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetPin(c.Request.Context(), biz, req))
}

// verifyPin exchanges a PIN for a purpose-bound, single-use reference (the only route a PIN is ever sent to).
func (ct *controller) verifyPin(c *gin.Context) {
	biz, user, ok := ct.bizUser(c)
	if !ok {
		return
	}
	var req VerifyPinReq
	if !ct.bindJSON(c, &req) {
		return
	}
	sid, _ := uuid.Parse(ct.sessionID(c))
	httpx.Result(ct.ru, c, ct.svc.VerifyPin(c.Request.Context(), biz, user, sid, req))
}

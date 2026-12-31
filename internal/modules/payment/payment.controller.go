package payment

import (
	"io"
	"net/http"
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

func (ct *controller) initiate(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req InitiateChargeReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.InitiateCharge(c.Request.Context(), biz, req))
}

// guestInitiate is the public guest Pay-now (FLAG-23): no auth, the table token is the handle. It
// resolves the order by ref within the token's table and creates a real pending charge + hostedUrl.
func (ct *controller) guestInitiate(c *gin.Context) {
	token := strings.TrimSpace(c.Param("tableToken"))
	if token == "" {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	var req GuestChargeReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.InitiateGuestCharge(c.Request.Context(), token, req))
}

func (ct *controller) cash(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req RecordCashReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RecordCash(c.Request.Context(), biz, req))
}

func (ct *controller) refund(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req RefundReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Refund(c.Request.Context(), biz, req))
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
	httpx.Result(ct.ru, c, ct.svc.GetPayment(c.Request.Context(), biz, id))
}

// verify is the staff/owner on-demand "check this payment now" — verify against the provider and
// return fresh state, arming a background poll if still pending.
func (ct *controller) verify(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.VerifyNow(c.Request.Context(), biz, id))
}

// guestVerify is the PUBLIC guest "I've paid" tap: verify by the unguessable payment ref the guest
// holds. No auth — the ref is the handle (same posture as the order tracker).
func (ct *controller) guestVerify(c *gin.Context) {
	ref := strings.TrimSpace(c.Param("ref"))
	if ref == "" {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.VerifyNowByRef(c.Request.Context(), ref))
}

func (ct *controller) listForOrder(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	orderID, ok := ct.idParam(c, "id") // param name must match the route's `:id` (shared with order)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListForOrder(c.Request.Context(), biz, orderID))
}

// webhook reads the RAW body (signature is over the raw bytes, RFC §6f.ii) and returns 200 fast.
// Public + unauthenticated by design — never behind the payments kill-switch.
func (ct *controller) webhook(provider string) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20)) // 1 MiB cap
		if err != nil {
			ct.ru.FailCode(c, codes.ReqMalformed)
			return
		}
		headers := map[string]string{}
		for k := range c.Request.Header {
			headers[k] = c.Request.Header.Get(k)
		}
		res := ct.svc.HandleWebhook(c.Request.Context(), provider, raw, headers)
		if !res.IsOk() {
			// a bad signature is the one case we reject; everything else acks 200 so the provider
			// stops retrying a payload we've recorded.
			ct.ru.Fail(c, *res.Failure())
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// bizUser is biz + the signed-in person's id (refund requests record who asked and who decided).
func (ct *controller) bizUser(c *gin.Context) (uuid.UUID, uuid.UUID, bool) {
	bizS, _, userS, authed := ct.principal(c)
	if !authed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, uuid.UUID{}, false
	}
	b, err1 := uuid.Parse(bizS)
	u, err2 := uuid.Parse(userS)
	if err1 != nil || err2 != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, uuid.UUID{}, false
	}
	return b, u, true
}

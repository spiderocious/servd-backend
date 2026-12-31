package subscription

import (
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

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

// plans is PUBLIC (no business scope) — the pricing page reads it before signup.
func (ct *controller) plans(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.ListPlans(c.Request.Context()))
}

func (ct *controller) billing(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GetBilling(c.Request.Context(), biz))
}

func (ct *controller) changePlan(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req ChangePlanReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ChangePlan(c.Request.Context(), biz, req))
}

// setBillingContact sets/clears the billing contact email (#12).
func (ct *controller) setBillingContact(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req SetBillingContactReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetBillingContact(c.Request.Context(), biz, req))
}

func (ct *controller) setCard(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req SetCardReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetCard(c.Request.Context(), biz, req))
}

// initiateCardSetup opens a hosted add-card session (FLAG-02). The body's email is optional (used by
// the provider for the hosted page); an absent/empty body is fine.
func (ct *controller) initiateCardSetup(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	_ = c.ShouldBindJSON(&req) // body is optional; ignore a bind error on an empty/absent body
	httpx.Result(ct.ru, c, ct.svc.InitiateCardSetup(c.Request.Context(), biz, req.Email))
}

// startSubscription is the general "start a subscription for any purpose" surface (sprint 016). The
// body carries amounts as minor units + currency; the controller builds money.Money. chargeNow/
// totalAmount let a consumer express an ordinary paid subscription (equal) or a partial-now charge
// (chargeNow < totalAmount) — the module has no trial concept of its own.
func (ct *controller) startSubscription(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var body struct {
		Purpose          string `json:"purpose"`
		PlanCode         string `json:"planCode"`
		Cycle            string `json:"cycle"`
		ChargeNowMinor   int64  `json:"chargeNowMinor"`
		TotalAmountMinor int64  `json:"totalAmountMinor"`
		Currency         string `json:"currency"`
		Email            string `json:"email"`
		Reference        string `json:"reference"`
	}
	if !ct.bindJSON(c, &body) {
		return
	}
	cur := money.Currency(body.Currency)
	if body.Currency == "" {
		cur = money.NGN
	}
	httpx.Result(ct.ru, c, ct.svc.Start(c.Request.Context(), biz, StartSubscriptionReq{
		Purpose: body.Purpose, PlanCode: body.PlanCode, Cycle: body.Cycle,
		ChargeNow: money.New(body.ChargeNowMinor, cur), TotalAmount: money.New(body.TotalAmountMinor, cur),
		Email: body.Email, Reference: body.Reference,
	}))
}

func (ct *controller) cancel(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Cancel(c.Request.Context(), biz))
}

func (ct *controller) pause(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req PauseReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Pause(c.Request.Context(), biz, req))
}

func (ct *controller) resume(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Resume(c.Request.Context(), biz))
}

func (ct *controller) listInvoices(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListInvoices(c.Request.Context(), biz))
}

func (ct *controller) getInvoice(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GetInvoice(c.Request.Context(), biz, id))
}

// invoicePDF renders/serves the invoice as a branded PDF and returns a short-lived presigned download
// URL (the client opens downloadUrl). Owner-scoped; a tenant mismatch is a not-found.
func (ct *controller) invoicePDF(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.InvoicePDF(c.Request.Context(), biz, id))
}

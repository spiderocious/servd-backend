package wallet

import (
	"context"
	"strconv"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/pinref"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// controller is the HTTP boundary (RFC §2d). *gin.Context stops here; the service takes typed input
// and returns a ServiceResult. Admin routes resolve no tenant (platform scope); the owner route
// resolves the business from the owner principal.
type controller struct {
	svc            Service
	ru             *httpx.ResponseUtil
	ownerPrincipal OwnerPrincipalFunc
	hasPin         func(ctx context.Context, businessID string) (bool, error)
}

func (ct *controller) withHasPin(f func(ctx context.Context, businessID string) (bool, error)) *controller {
	ct.hasPin = f
	return ct
}

// OwnerPrincipalFunc pulls the business id off the gin context for the owner Finance read. Injected at
// the composition root from identity, so the wallet module never imports identity.
type OwnerPrincipalFunc func(c *gin.Context) (businessID string, ok bool)

func newController(svc Service, ru *httpx.ResponseUtil, ownerPrincipal OwnerPrincipalFunc) *controller {
	return &controller{svc: svc, ru: ru, ownerPrincipal: ownerPrincipal}
}

// --- admin money console ---

func (ct *controller) platformOverview(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.PlatformOverview(c.Request.Context()))
}

func (ct *controller) walletDetail(c *gin.Context) {
	limit := int32(0)
	if l := c.Query("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil {
			limit = int32(n)
		}
	}
	httpx.Result(ct.ru, c, ct.svc.WalletDetail(c.Request.Context(), c.Param("accountNo"), limit))
}

func (ct *controller) topUp(c *gin.Context) {
	var req TopUpReq
	if err := c.ShouldBindJSON(&req); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.TopUp(c.Request.Context(), req))
}

func (ct *controller) freeze(c *gin.Context) {
	var req FreezeReq
	if err := c.ShouldBindJSON(&req); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetFrozen(c.Request.Context(), c.Param("accountNo"), req.Frozen))
}

// --- owner finance ---

func (ct *controller) ownerWallets(c *gin.Context) {
	bizID, ok := ct.ownerBiz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.OwnerWallets(c.Request.Context(), bizID))
}

func (ct *controller) ownerAutoPayout(c *gin.Context) {
	bizID, ok := ct.ownerBiz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.OwnerAutoPayout(c.Request.Context(), bizID))
}

func (ct *controller) setOwnerAutoPayout(c *gin.Context) {
	bizID, ok := ct.ownerBiz(c)
	if !ok {
		return
	}
	var req SetAutoPayoutReq
	if err := c.ShouldBindJSON(&req); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	if req.Enabled && ct.hasPin != nil {
		// Turning automatic payouts ON needs a payout PIN to exist, so every later change is PIN-guarded.
		has, err := ct.hasPin(c.Request.Context(), bizID.String())
		if err != nil {
			ct.ru.FailCode(c, codes.ServerFault)
			return
		}
		if !has {
			ct.ru.FailCode(c, pinref.CodeNotSet)
			return
		}
	}
	httpx.Result(ct.ru, c, ct.svc.SetOwnerAutoPayout(c.Request.Context(), bizID, req))
}

// ownerBiz resolves + parses the business id from the owner principal, failing 401 on either miss.
func (ct *controller) ownerBiz(c *gin.Context) (uuid.UUID, bool) {
	bizS, ok := ct.ownerPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.Nil, false
	}
	bizID, err := uuid.Parse(bizS)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.Nil, false
	}
	return bizID, true
}

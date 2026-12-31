package partner

import (
	"context"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// PrincipalFunc pulls the partner id off an aud:partner gin context.
type PrincipalFunc func(c *gin.Context) (partnerID string, ok bool)

// controllerService is the slice of the service the controller depends on.
type controllerService interface {
	SignUp(ctx context.Context, req SignUpReq) httpx.ServiceResult[PartnerView]
	RequestOTP(ctx context.Context, req OTPStartReq) httpx.ServiceResult[struct{}]
	VerifyOTP(ctx context.Context, req OTPVerifyReq) httpx.ServiceResult[SessionView]
	Me(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[PartnerView]
	Dashboard(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[DashboardView]
	UpdateProfile(ctx context.Context, partnerID uuid.UUID, req ProfileReq) httpx.ServiceResult[PartnerView]
	CloseAccount(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[struct{}]
	GetConfig(ctx context.Context) httpx.ServiceResult[AccrualConfigView]
	SetConfig(ctx context.Context, req AccrualConfigReq) httpx.ServiceResult[AccrualConfigView]
}

type controller struct {
	svc       controllerService
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

func newController(svc controllerService, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, ru: ru, principal: pf}
}

func (ct *controller) me(c *gin.Context) (uuid.UUID, bool) {
	s, ok := ct.principal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, false
	}
	id, err := uuid.Parse(s)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, false
	}
	return id, true
}

func (ct *controller) bind(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return false
	}
	return true
}

// --- public (no auth) ---

func (ct *controller) signUp(c *gin.Context) {
	var req SignUpReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SignUp(c.Request.Context(), req))
}

func (ct *controller) requestOTP(c *gin.Context) {
	var req OTPStartReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RequestOTP(c.Request.Context(), req))
}

func (ct *controller) verifyOTP(c *gin.Context) {
	var req OTPVerifyReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.VerifyOTP(c.Request.Context(), req))
}

// --- authed (aud:partner) ---

func (ct *controller) getMe(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Me(c.Request.Context(), id))
}

func (ct *controller) dashboard(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Dashboard(c.Request.Context(), id))
}

func (ct *controller) updateProfile(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	var req ProfileReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.UpdateProfile(c.Request.Context(), id, req))
}

func (ct *controller) closeAccount(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CloseAccount(c.Request.Context(), id))
}

// --- admin (aud:admin) ---

func (ct *controller) getConfig(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.GetConfig(c.Request.Context()))
}

func (ct *controller) setConfig(c *gin.Context) {
	var req AccrualConfigReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetConfig(c.Request.Context(), req))
}

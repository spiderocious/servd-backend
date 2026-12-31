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
	VerifyOTP(ctx context.Context, req OTPVerifyReq, dev DeviceInfo) httpx.ServiceResult[SessionView]
	Me(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[PartnerView]
	Dashboard(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[DashboardView]
	UpdateProfile(ctx context.Context, partnerID uuid.UUID, req ProfileReq) httpx.ServiceResult[PartnerView]
	CloseAccount(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[struct{}]
	GetConfig(ctx context.Context) httpx.ServiceResult[AccrualConfigView]
	SetConfig(ctx context.Context, req AccrualConfigReq) httpx.ServiceResult[AccrualConfigView]

	// Settings → Security
	SecurityStatus(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[SecurityStatusView]
	EnrolTotp(ctx context.Context, partnerID uuid.UUID, accountLabel string) httpx.ServiceResult[TotpEnrolView]
	VerifyTotp(ctx context.Context, partnerID uuid.UUID, code string) httpx.ServiceResult[TotpEnabledView]
	DisableTotp(ctx context.Context, partnerID uuid.UUID, code string) httpx.ServiceResult[struct{}]
	SetLoginAlerts(ctx context.Context, partnerID uuid.UUID, enabled bool) httpx.ServiceResult[SecurityStatusView]
	SetLogo(ctx context.Context, partnerID uuid.UUID, url string) httpx.ServiceResult[PartnerView]
	ListDevices(ctx context.Context, partnerID uuid.UUID, currentToken string) httpx.ServiceResult[[]DeviceView]
	SignOutDevice(ctx context.Context, partnerID, sessionID uuid.UUID) httpx.ServiceResult[struct{}]
	SignOutOtherDevices(ctx context.Context, partnerID uuid.UUID, currentToken string) httpx.ServiceResult[struct{}]
}

// payoutControllerService is the slice of the payout service the controller depends on.
type payoutControllerService interface {
	ListAccounts(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[[]AccountView]
	ResolveAccount(ctx context.Context, req ResolveAccountReq) httpx.ServiceResult[ResolvedAccountView]
	AddAccount(ctx context.Context, partnerID uuid.UUID, req AddAccountReq) httpx.ServiceResult[AccountView]
	SetDefaultAccount(ctx context.Context, partnerID, accountID uuid.UUID) httpx.ServiceResult[struct{}]
	PinStatus(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[PinView]
	SetPin(ctx context.Context, partnerID uuid.UUID, req SetPinReq) httpx.ServiceResult[PinView]
	Balance(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[PayoutBalanceView]
	ListPayouts(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[[]PayoutView]
	Request(ctx context.Context, partnerID uuid.UUID, req RequestPayoutReq) httpx.ServiceResult[PayoutView]
	GetAutoPayout(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[AutoPayoutView]
	SetAutoPayout(ctx context.Context, partnerID uuid.UUID, req SetAutoPayoutReq) httpx.ServiceResult[AutoPayoutView]
}

type controller struct {
	svc       controllerService
	payout    payoutControllerService
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

func newController(svc controllerService, payout payoutControllerService, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, payout: payout, ru: ru, principal: pf}
}

func (ct *controller) idParam(c *gin.Context, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		ct.ru.FailCode(c, codes.ReqValidation)
		return uuid.UUID{}, false
	}
	return id, true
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
	httpx.Result(ct.ru, c, ct.svc.VerifyOTP(c.Request.Context(), req, deviceInfo(c)))
}

// deviceInfo derives a signed-in-device context from the request: a human label from the User-Agent
// and the client IP. Location is left nil (geo-IP resolution is not wired in this build).
func deviceInfo(c *gin.Context) DeviceInfo {
	label := deviceLabelFromUA(c.GetHeader("User-Agent"))
	ip := c.ClientIP()
	var ipPtr *string
	if ip != "" {
		ipPtr = &ip
	}
	return DeviceInfo{DeviceLabel: label, IP: ipPtr}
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

// --- Settings → Security (aud:partner) ---

func (ct *controller) securityStatus(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SecurityStatus(c.Request.Context(), id))
}

func (ct *controller) enrolTotp(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	// The account label shown in the authenticator app is the partner's email (looked up server-side).
	label := "partner"
	if res := ct.svc.Me(c.Request.Context(), id); res.IsOk() {
		label = res.Value().Email
	}
	httpx.Result(ct.ru, c, ct.svc.EnrolTotp(c.Request.Context(), id, label))
}

func (ct *controller) verifyTotp(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	var req CodeReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.VerifyTotp(c.Request.Context(), id, req.Code))
}

func (ct *controller) disableTotp(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	var req CodeReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.DisableTotp(c.Request.Context(), id, req.Code))
}

func (ct *controller) setLoginAlerts(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	var req ToggleReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetLoginAlerts(c.Request.Context(), id, req.Enabled))
}

func (ct *controller) setLogo(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	var req LogoReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetLogo(c.Request.Context(), id, req.LogoUrl))
}

func (ct *controller) listDevices(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListDevices(c.Request.Context(), id, currentToken(c)))
}

func (ct *controller) signOutDevice(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	sessionID, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SignOutDevice(c.Request.Context(), id, sessionID))
}

func (ct *controller) signOutOtherDevices(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SignOutOtherDevices(c.Request.Context(), id, currentToken(c)))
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

// --- payout handlers (aud:partner) ---

func (ct *controller) listAccounts(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.payout.ListAccounts(c.Request.Context(), id))
}

func (ct *controller) resolveAccount(c *gin.Context) {
	if _, ok := ct.me(c); !ok {
		return
	}
	var req ResolveAccountReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.payout.ResolveAccount(c.Request.Context(), req))
}

func (ct *controller) addAccount(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	var req AddAccountReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.payout.AddAccount(c.Request.Context(), id, req))
}

func (ct *controller) setDefaultAccount(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	accID, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.payout.SetDefaultAccount(c.Request.Context(), id, accID))
}

func (ct *controller) pinStatus(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.payout.PinStatus(c.Request.Context(), id))
}

func (ct *controller) setPin(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	var req SetPinReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.payout.SetPin(c.Request.Context(), id, req))
}

func (ct *controller) payoutBalance(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.payout.Balance(c.Request.Context(), id))
}

func (ct *controller) listPayouts(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.payout.ListPayouts(c.Request.Context(), id))
}

func (ct *controller) requestPayout(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	var req RequestPayoutReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.payout.Request(c.Request.Context(), id, req))
}

func (ct *controller) getAutoPayout(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.payout.GetAutoPayout(c.Request.Context(), id))
}

func (ct *controller) setAutoPayout(c *gin.Context) {
	id, ok := ct.me(c)
	if !ok {
		return
	}
	var req SetAutoPayoutReq
	if !ct.bind(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.payout.SetAutoPayout(c.Request.Context(), id, req))
}

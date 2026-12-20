package identity

import (
	"strings"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// controller is the HTTP boundary (RFC §2d): parse + validate the request, call the service, and
// hand the ServiceResult to ResponseUtil. It never contains business logic and never touches a
// datastore. *gin.Context stops here.
type controller struct {
	svc               *service
	ru                *httpx.ResponseUtil
	trustedProxyCount int // for resolving the real client IP of a login (owner gap d)
}

func newController(svc *service, ru *httpx.ResponseUtil, trustedProxyCount int) *controller {
	return &controller{svc: svc, ru: ru, trustedProxyCount: trustedProxyCount}
}

// deviceFrom derives the login's device context from the request: a human device label parsed from
// the User-Agent + the real client IP (spoof-resistant, same rule as the rate limiter). Server-side
// only — never read from the body. Owner gap d.
func (ct *controller) deviceFrom(c *gin.Context) DeviceInfo {
	return DeviceInfo{
		Label: deviceLabel(c.Request.UserAgent()),
		IP:    httpx.ClientIP(c, ct.trustedProxyCount),
	}
}

// bindJSON decodes the body; a malformed body is SV-REQ-ERR-0001 (client 400), not a 500.
func (ct *controller) bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return false
	}
	return true
}

// --- OTP ---

func (ct *controller) requestOTP(c *gin.Context) {
	var in OTPRequestInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RequestOTP(c.Request.Context(), in))
}

// --- signup / login / refresh / logout ---

// signup is the signup INTENT (auth-method negotiation). With no `code` in the body it INITIATES —
// issues + sends the signup OTP and returns a ChallengeView. With a `code` present it is the verify/
// create step (existing behaviour). Dispatching on the presence of `code` keeps this a single intent
// endpoint; the empty-code branch no longer requires the client to have called /auth/otp first.
func (ct *controller) signup(c *gin.Context) {
	var in SignupInputWithCode
	if !ct.bindJSON(c, &in) {
		return
	}
	if strings.TrimSpace(in.Code) == "" {
		httpx.Result(ct.ru, c, ct.svc.SignupInitiate(c.Request.Context(), in.Email))
		return
	}
	in.Device = ct.deviceFrom(c)
	httpx.Result(ct.ru, c, ct.svc.Signup(c.Request.Context(), in))
}

// login is the login INTENT. No `code` → INITIATE (issue the challenge; email sent only if the
// account exists — see LoginInitiate); `code` present → verify and mint tokens (existing behaviour).
func (ct *controller) login(c *gin.Context) {
	var in LoginInput
	if !ct.bindJSON(c, &in) {
		return
	}
	if strings.TrimSpace(in.Code) == "" {
		httpx.Result(ct.ru, c, ct.svc.LoginInitiate(c.Request.Context(), in.Email))
		return
	}
	in.Device = ct.deviceFrom(c)
	httpx.Result(ct.ru, c, ct.svc.Login(c.Request.Context(), in))
}

func (ct *controller) refresh(c *gin.Context) {
	var in RefreshInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Refresh(c.Request.Context(), in))
}

// authorize mints a cross-app login code (sprint 011). The client IP is derived server-side (same
// rule as login) and binds the code to the issuing browser — never read from the body.
func (ct *controller) authorize(c *gin.Context) {
	var in AuthorizeInput
	if !ct.bindJSON(c, &in) {
		return
	}
	in.Device = ct.deviceFrom(c)
	httpx.Result(ct.ru, c, ct.svc.Authorize(c.Request.Context(), in))
}

// exchange trades a code for the real tokens (sprint 011). Two things are read server-side, never
// from the JSON body: the exchanging client IP (IP-bind) and the X-Servd-App slug (the app
// self-identifies which audience it expects the code to carry).
func (ct *controller) exchange(c *gin.Context) {
	var in ExchangeInput
	if !ct.bindJSON(c, &in) {
		return
	}
	in.App = strings.TrimSpace(c.GetHeader("X-Servd-App"))
	in.Device = ct.deviceFrom(c)
	httpx.Result(ct.ru, c, ct.svc.Exchange(c.Request.Context(), in))
}

func (ct *controller) logout(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Logout(c.Request.Context(), LogoutInput{SessionID: p.SessionID, UserID: p.UserID}))
}

// --- me ---

func (ct *controller) me(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GetUser(c.Request.Context(), p.BusinessID, p.UserID))
}

// --- PIN ---

func (ct *controller) setPIN(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	var in PinInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetPIN(c.Request.Context(), p.BusinessID, in))
}

func (ct *controller) verifyPIN(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	var in PinInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.VerifyPIN(c.Request.Context(), p.BusinessID, in))
}

// --- roles (owner-only) ---

func (ct *controller) permissionsCatalogue(c *gin.Context) {
	// static catalogue, served so the owner UI renders every toggle; wrapped in the envelope.
	ct.ru.OK(c, CodeMe, gin.H{"permissions": permissionCatalogue()})
}

func (ct *controller) listRoles(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListRoles(c.Request.Context(), p.BusinessID))
}

func (ct *controller) createRole(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	var in RoleInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateRole(c.Request.Context(), p.BusinessID, in))
}

func (ct *controller) listStaff(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListStaff(c.Request.Context(), p.BusinessID))
}

func (ct *controller) createStaff(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	var in StaffInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateStaff(c.Request.Context(), p.BusinessID, in))
}

func (ct *controller) updateStaff(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	userID, err := uuid.Parse(c.Param("staffId"))
	if err != nil {
		ct.ru.FailCode(c, CodeValidation)
		return
	}
	var in StaffUpdateInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.UpdateStaff(c.Request.Context(), p.BusinessID, userID, in))
}

// removeStaff hard-deletes a staff member (#7, DELETE /owner/staff/:staffId).
func (ct *controller) removeStaff(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	userID, err := uuid.Parse(c.Param("staffId"))
	if err != nil {
		ct.ru.FailCode(c, CodeValidation)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RemoveStaff(c.Request.Context(), p.BusinessID, userID))
}

func (ct *controller) updateRole(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	roleID, err := uuid.Parse(c.Param("roleId"))
	if err != nil {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	var in RoleInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.UpdateRole(c.Request.Context(), p.BusinessID, roleID, in))
}

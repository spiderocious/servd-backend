package identity

import (
	"strings"

	"servd/backend/internal/platform/auth"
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

// signupIdentity (sprint 021 F5): the slimmed identity-only signup — {email,name,code} → identity +
// identity token (carried into the onboarding wizard). No business is created here.
func (ct *controller) signupIdentity(c *gin.Context) {
	var in SignupIdentityInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SignupIdentity(c.Request.Context(), in))
}

// accesses (sprint 021 F3, direct-mode login): verify one OTP, return the identity's flattened access
// list + a short-lived identity token the picker uses to authorize each pick.
func (ct *controller) accesses(c *gin.Context) {
	var in AccessesInput
	if !ct.bindJSON(c, &in) {
		return
	}
	in.Device = ct.deviceFrom(c)
	httpx.Result(ct.ru, c, ct.svc.ListAccesses(c.Request.Context(), in))
}

// myAccesses (sprint 021 F8, in-app switcher): the authenticated identity's accesses — no OTP, resolved
// from the session's user. Powers the restaurant/access switcher in the owner + staff shells.
func (ct *controller) myAccesses(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.MyAccesses(c.Request.Context(), p.UserID))
}

// --- Onboarding wizard (sprint 021 F5/F6/F7). All authorized by the identity token in the body. ---

func (ct *controller) onboardingCreateBusiness(c *gin.Context) {
	var in OnboardingCreateInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateBusinessForIdentity(c.Request.Context(), in))
}

func (ct *controller) onboardingGet(c *gin.Context) {
	token := c.Query("identityToken")
	businessID, err := uuid.Parse(c.Query("businessId"))
	if err != nil {
		ct.ru.FailCode(c, CodeValidation)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GetOnboarding(c.Request.Context(), token, businessID))
}

func (ct *controller) onboardingAdvance(c *gin.Context) {
	var in OnboardingAdvanceInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.AdvanceOnboarding(c.Request.Context(), in))
}

func (ct *controller) onboardingComplete(c *gin.Context) {
	var in OnboardingCompleteInput
	if !ct.bindJSON(c, &in) {
		return
	}
	in.Device = ct.deviceFrom(c)
	httpx.Result(ct.ru, c, ct.svc.CompleteOnboarding(c.Request.Context(), in))
}

// --- onboarding checkout (F7): plans + hosted add-card + subscribe, under the identity token ---

func (ct *controller) onboardingPlans(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.ListOnboardingPlans(c.Request.Context(), c.Query("identityToken")))
}

func (ct *controller) onboardingSubscribe(c *gin.Context) {
	var in OnboardingSubscribeInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SubscribeOnboarding(c.Request.Context(), in))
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

// pinTarget decides whose PIN a request may act on (F-002). The body's userId used to be trusted, so any
// logged-in staff member could set the owner's PIN or burn a colleague's attempts. A request now acts on
// the CALLER by default; acting on someone else is allowed only when allowOthers is set (PIN reset) and the
// caller is the owner or holds manage-staff.
func pinTarget(p Principal, bodyUserID string, allowOthers bool) (string, bool) {
	own := p.UserID.String()
	target := strings.TrimSpace(bodyUserID)
	if target == "" || target == own {
		return own, true
	}
	if allowOthers && (p.Audience == auth.AudOwner || p.HasPerm(auth.PermManageStaff)) {
		return target, true
	}
	return "", false
}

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
	target, allowed := pinTarget(p, in.UserID, true)
	if !allowed {
		ct.ru.FailCode(c, codes.Forbidden)
		return
	}
	in.UserID = target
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
	// Verification is always for the caller (re-lock / step-up); nobody probes a colleague's PIN.
	target, allowed := pinTarget(p, in.UserID, false)
	if !allowed {
		ct.ru.FailCode(c, codes.Forbidden)
		return
	}
	in.UserID = target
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
	in.Actor = &Actor{UserID: p.UserID, Set: p.Set}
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
	in.Actor = &Actor{UserID: p.UserID, Set: p.Set}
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
	in.Actor = &Actor{UserID: p.UserID, Set: p.Set}
	httpx.Result(ct.ru, c, ct.svc.UpdateRole(c.Request.Context(), p.BusinessID, roleID, in))
}

// resetRole restores a built-in role to the current template (POST /owner/roles/:roleId/reset, D22-14).
func (ct *controller) resetRole(c *gin.Context) {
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
	httpx.Result(ct.ru, c, ct.svc.ResetRole(c.Request.Context(), p.BusinessID, roleID, &Actor{UserID: p.UserID, Set: p.Set}))
}

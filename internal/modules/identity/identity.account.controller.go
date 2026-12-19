package identity

import (
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Account-security HTTP handlers (#1 password, #2 2FA, #4 sessions). All act on the authenticated
// user themselves — userID + sid come from the token via CurrentPrincipal, never from the body/path.

// #1 ----------------------------------------------------------------------------------------------

func (ct *controller) changePassword(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	var in ChangePasswordInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ChangePassword(c.Request.Context(), p.UserID, in))
}

// #2 ----------------------------------------------------------------------------------------------

func (ct *controller) twoFactorStatus(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.TwoFactorStatus(c.Request.Context(), p.UserID))
}

func (ct *controller) enrolTotp(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	// Label the authenticator entry with the user's email when we have it, else the user id.
	label := p.UserID.String()
	if u := ct.svc.GetUser(c.Request.Context(), p.BusinessID, p.UserID); u.IsOk() && u.Value().Email != nil && *u.Value().Email != "" {
		label = *u.Value().Email
	}
	httpx.Result(ct.ru, c, ct.svc.EnrolTotp(c.Request.Context(), p.UserID, label))
}

func (ct *controller) verifyTotp(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	var in TotpVerifyInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.VerifyTotp(c.Request.Context(), p.UserID, in.Code))
}

func (ct *controller) disableTotp(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	var in TotpVerifyInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.DisableTotp(c.Request.Context(), p.UserID, in.Code))
}

func (ct *controller) regenerateBackupCodes(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	var in TotpVerifyInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RegenerateBackupCodes(c.Request.Context(), p.UserID, in.Code))
}

// #4 ----------------------------------------------------------------------------------------------

func (ct *controller) listSessions(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListSessions(c.Request.Context(), p.UserID, p.SessionID))
}

func (ct *controller) revokeSession(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	sid, err := uuid.Parse(c.Param("sessionId"))
	if err != nil {
		ct.ru.FailCode(c, CodeValidation)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RevokeSession(c.Request.Context(), p.UserID, sid))
}

func (ct *controller) revokeOtherSessions(c *gin.Context) {
	p, ok := CurrentPrincipal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RevokeOtherSessions(c.Request.Context(), p.UserID, p.SessionID))
}

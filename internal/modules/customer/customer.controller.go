package customer

import (
	"context"
	"net/url"
	"strconv"
	"strings"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// PrincipalFunc pulls (businessID, branchScope, userID) off the gin context (same shape as other modules).
type PrincipalFunc func(c *gin.Context) (businessID, branchScope, userID string, ok bool)

// controllerService is the slice of the service the controller depends on.
type controllerService interface {
	List(ctx context.Context, businessID uuid.UUID, search string, page, pageSize int) httpx.ServiceResult[CustomerList]
	Detail(ctx context.Context, businessID uuid.UUID, phone string) httpx.ServiceResult[CustomerHeader]
	Orders(ctx context.Context, businessID uuid.UUID, phone string, page, pageSize int) httpx.ServiceResult[CustomerOrders]
	Usual(ctx context.Context, businessID uuid.UUID, phone string) httpx.ServiceResult[CustomerUsual]
	Notes(ctx context.Context, businessID uuid.UUID, phone string) httpx.ServiceResult[[]NoteRow]
	Delete(ctx context.Context, businessID uuid.UUID, phone string) httpx.ServiceResult[struct{}]
}

type controller struct {
	svc       controllerService
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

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

// phoneParam reads the :phone path segment (URL-decoded). Phones can contain "+", so the guest app
// encodes them; we decode and validate it's non-empty.
func (ct *controller) phoneParam(c *gin.Context) (string, bool) {
	raw := c.Param("phone")
	dec, err := url.PathUnescape(raw)
	if err != nil {
		dec = raw
	}
	dec = strings.TrimSpace(dec)
	if dec == "" {
		ct.ru.FailCode(c, codes.ReqValidation)
		return "", false
	}
	return dec, true
}

func pageParams(c *gin.Context) (int, int) {
	page, _ := strconv.Atoi(c.Query("page"))
	pageSize, _ := strconv.Atoi(c.Query("pageSize"))
	return page, pageSize
}

func (ct *controller) list(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	page, pageSize := pageParams(c)
	httpx.Result(ct.ru, c, ct.svc.List(c.Request.Context(), biz, c.Query("search"), page, pageSize))
}

func (ct *controller) detail(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	phone, ok := ct.phoneParam(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Detail(c.Request.Context(), biz, phone))
}

func (ct *controller) orders(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	phone, ok := ct.phoneParam(c)
	if !ok {
		return
	}
	page, pageSize := pageParams(c)
	httpx.Result(ct.ru, c, ct.svc.Orders(c.Request.Context(), biz, phone, page, pageSize))
}

func (ct *controller) usual(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	phone, ok := ct.phoneParam(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Usual(c.Request.Context(), biz, phone))
}

func (ct *controller) notes(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	phone, ok := ct.phoneParam(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Notes(c.Request.Context(), biz, phone))
}

func (ct *controller) del(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	phone, ok := ct.phoneParam(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Delete(c.Request.Context(), biz, phone))
}

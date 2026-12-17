package report

import (
	"strconv"
	"strings"
	"time"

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

// rangeFrom resolves the report window from query params. `range` is a shorthand (today|7d|30d|
// 90d|mtd); explicit `from`/`to` (RFC3339 or date) override it. Default: last 30 days.
func rangeFrom(c *gin.Context) Range {
	now := time.Now().UTC()
	// explicit from/to wins
	if fromS := c.Query("from"); fromS != "" {
		from := parseTime(fromS, now.AddDate(0, 0, -30))
		to := parseTime(c.Query("to"), now)
		return Range{From: from, To: to}
	}
	switch strings.ToLower(c.Query("range")) {
	case "today":
		return Range{From: startOfDay(now), To: now}
	case "7d":
		return Range{From: now.AddDate(0, 0, -7), To: now}
	case "90d":
		return Range{From: now.AddDate(0, 0, -90), To: now}
	case "mtd":
		return Range{From: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), To: now}
	default: // "30d" and anything unrecognised
		return Range{From: now.AddDate(0, 0, -30), To: now}
	}
}

func startOfDay(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func parseTime(s string, def time.Time) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC()
	}
	return def
}

// branchFrom reads an optional ?branch= filter.
func branchFrom(c *gin.Context) *uuid.UUID {
	b := strings.TrimSpace(c.Query("branch"))
	if b == "" {
		return nil
	}
	if id, err := uuid.Parse(b); err == nil {
		return &id
	}
	return nil
}

func (ct *controller) summary(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Summary(c.Request.Context(), biz, branchFrom(c), rangeFrom(c)))
}

func (ct *controller) sales(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Sales(c.Request.Context(), biz, branchFrom(c), rangeFrom(c)))
}

func (ct *controller) payments(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Payments(c.Request.Context(), biz, rangeFrom(c)))
}

func (ct *controller) waiterCalls(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.WaiterCalls(c.Request.Context(), biz, branchFrom(c), rangeFrom(c)))
}

// topN reads an optional ?top= cap on the per-item list (0/absent/invalid = no cap).
func topN(c *gin.Context) int {
	n, err := strconv.Atoi(strings.TrimSpace(c.Query("top")))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (ct *controller) salesItems(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SalesByItem(c.Request.Context(), biz, branchFrom(c), rangeFrom(c), topN(c)))
}

func (ct *controller) waiterCallsBreakdown(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.WaiterCallsBreakdown(c.Request.Context(), biz, branchFrom(c), rangeFrom(c)))
}

func (ct *controller) summaryCompare(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SummaryCompare(c.Request.Context(), biz, branchFrom(c), rangeFrom(c)))
}

package server

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"servd/backend/internal/modules/identity"
	"servd/backend/internal/platform/audit"

	"github.com/gin-gonic/gin"
)

// auditWrites records ONE audit event for every successful write a signed-in restaurant person makes through the owner or staff
// APIs (QA 2027-01-01: the Audit log claimed "every change made in Servd" but only bulk menu/table actions wrote anything, and the
// screen showed fabricated rows). It records who, what (a readable label derived from the route), which entity ids were in the URL,
// and the request trace id. It never stores request or response bodies (they can hold PINs, emails, prices). Best-effort: a failed
// write is logged and never changes the response.
func auditWrites(sink func() audit.Writer, log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		w := sink()
		if w == nil {
			return
		}
		if c.Request.Method == "GET" || c.Request.Method == "HEAD" || c.Request.Method == "OPTIONS" {
			return
		}
		if st := c.Writer.Status(); st < 200 || st >= 300 {
			return
		}
		route := c.FullPath()
		i := strings.Index(route, "/owner/")
		if i < 0 {
			i = strings.Index(route, "/staff/")
		}
		if i < 0 {
			return
		}
		p, ok := identity.CurrentPrincipal(c)
		if !ok || p.BusinessID.String() == "00000000-0000-0000-0000-000000000000" {
			return
		}
		rel := route[i:]
		label, noun := auditLabel(c.Request.Method, rel)
		ids := map[string]any{}
		for _, prm := range c.Params {
			ids[prm.Key] = prm.Value
		}
		ev := audit.Event{
			BusinessID: p.BusinessID.String(),
			Actor:      audit.Actor{UserID: p.UserID.String(), Role: p.Audience},
			Action:     c.Request.Method + " " + rel,
			Where:      "web",
			Details:    map[string]any{"label": label, "summary": noun, "route": rel, "ids": ids, "trace": c.Writer.Header().Get("X-Request-Id")},
		}
		if err := w.Write(context.WithoutCancel(c.Request.Context()), ev); err != nil {
			log.Warn("audit write failed", "route", rel, "err", err.Error())
		}
	}
}

// auditLabel turns "POST /owner/tables/:id/pause" into ("Paused table", "tables") and "PATCH /owner/taxes/:id" into ("Updated tax", "taxes").
func auditLabel(method, rel string) (label, noun string) {
	if l, ok := specialAuditLabels[method+" "+rel]; ok {
		return l[0], l[1]
	}
	var statics []string
	for i, seg := range strings.Split(strings.Trim(rel, "/"), "/") {
		if seg == "" || strings.HasPrefix(seg, ":") || i == 0 { // i == 0 is the realm prefix (owner / staff)
			continue
		}
		statics = append(statics, seg)
	}
	if len(statics) == 0 {
		return method + " " + rel, ""
	}
	last := statics[len(statics)-1]
	verb := map[string]string{"POST": "Created", "PUT": "Saved", "PATCH": "Updated", "DELETE": "Deleted"}[method]
	noun = last
	if len(statics) > 1 && isActionWord(last) && strings.Contains(rel, ":") {
		noun = statics[len(statics)-2]
		verb = strings.ToUpper(last[:1]) + last[1:]
		verb = map[string]string{"Approve": "Approved", "Reject": "Rejected", "Pause": "Paused", "Resume": "Resumed", "Void": "Cancelled", "Serve": "Served", "Start": "Started", "Ready": "Marked ready", "Refund": "Refunded", "Cancel": "Cancelled", "Retry": "Retried", "Publish": "Published", "Accept": "Accepted", "Done": "Completed", "Pass": "Passed", "Reset": "Reset", "Verify": "Verified", "Default": "Set default"}[verb]
		if verb == "" {
			verb = strings.ToUpper(last[:1]) + last[1:]
		}
	}
	if verb == "" {
		verb = method
	}
	return verb + " " + singular(noun), noun
}

// a few routes whose generic label reads badly
var specialAuditLabels = map[string][2]string{
	"POST /staff/payments/cash":        {"Recorded cash payment", "payments"},
	"POST /staff/payments/charge":      {"Started card payment", "payments"},
	"POST /staff/payments/refund":      {"Refunded payment", "payments"},
	"PUT /owner/business/settings":     {"Changed restaurant settings", "settings"},
	"PATCH /owner/business/profile":    {"Edited restaurant profile", "profile"},
	"POST /owner/payouts":              {"Requested payout", "payouts"},
	"POST /staff/orders/:id/bump-prep": {"Added prep time to an order", "orders"},
}

func isActionWord(s string) bool {
	switch s {
	case "approve", "reject", "pause", "resume", "void", "serve", "start", "ready", "refund", "cancel", "retry", "publish", "accept", "done", "pass", "reset", "verify", "default":
		return true
	}
	return false
}

func singular(s string) string {
	s = strings.ReplaceAll(s, "-", " ")
	switch {
	case strings.HasSuffix(s, "ies"):
		return s[:len(s)-3] + "y"
	case strings.HasSuffix(s, "ses") || strings.HasSuffix(s, "xes"):
		return s[:len(s)-2]
	case strings.HasSuffix(s, "s") && !strings.HasSuffix(s, "ss"):
		return s[:len(s)-1]
	}
	return s
}

var _ = time.Now

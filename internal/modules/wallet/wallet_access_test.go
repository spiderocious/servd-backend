package wallet

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// Sprint 022 stage 0 (F-025): the owner Finance routes (wallet balances + automatic payouts) must sit
// behind the owner audience, not just a login. A staff token used to read balances and change auto-payout.

func routerFor(m *Module) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	m.Register(e.Group("/api/v1"))
	return e
}

func do(e *gin.Engine, method, path string) int {
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w.Code
}

func TestOwnerFinance_RefusesNonOwner(t *testing.T) {
	pass := func(c *gin.Context) { c.Next() }
	deny := func(c *gin.Context) { c.AbortWithStatus(http.StatusForbidden) }
	e := routerFor(&Module{ownerAuth: pass, requireOwner: deny})
	for _, r := range [][2]string{{"GET", "/api/v1/owner/wallets"}, {"GET", "/api/v1/owner/auto-payout"}, {"PUT", "/api/v1/owner/auto-payout"}} {
		if got := do(e, r[0], r[1]); got != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403 for a non-owner token", r[0], r[1], got)
		}
	}
}

func TestOwnerFinance_NotMountedWithoutOwnerGate(t *testing.T) {
	pass := func(c *gin.Context) { c.Next() }
	e := routerFor(&Module{ownerAuth: pass}) // requireOwner not wired
	if got := do(e, "GET", "/api/v1/owner/wallets"); got != http.StatusNotFound {
		t.Errorf("GET /owner/wallets = %d, want 404 (fail-closed: route absent when the owner gate is missing)", got)
	}
}

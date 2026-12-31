package identity

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Sprint 022 stage 0 (F-002): /auth/pin and /auth/pin/verify used to take the target userId from the
// request body and only check it was in the same business, so a waiter could overwrite the owner's PIN
// or burn a colleague's attempts. They now act on the CALLER unless the caller is the owner or holds
// manage-staff.

func pinRouter(svc *service, p Principal) *gin.Engine {
	gin.SetMode(gin.TestMode)
	ct := newController(svc, httpx.NewResponseUtil("en"), 0)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(principalKey, p); c.Next() })
	r.POST("/pin", ct.setPIN)
	r.POST("/pin/verify", ct.verifyPIN)
	return r
}

func postJSON(r *gin.Engine, path, body string) int {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w.Code
}

func twoPeople(t *testing.T) (repo *fakeRepo, svc *service, biz, ownerUser, waiterUser uuid.UUID) {
	t.Helper()
	repo = newFakeRepo()
	svc = newTestService(repo, &fakeOTP{code: "111111"}, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)
	ownerUser = ownerID(t, repo, "owner@shop.com")
	cs := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String()})
	if !cs.IsOk() {
		t.Fatalf("create staff: %s", cs.Failure().Code.Identity)
	}
	return repo, svc, biz, ownerUser, uuid.MustParse(cs.Value().ID)
}

func TestSetPIN_WaiterCannotSetTheOwnersPIN(t *testing.T) {
	repo, svc, biz, owner, waiter := twoPeople(t)
	r := pinRouter(svc, Principal{UserID: waiter, BusinessID: biz, Perms: []string{auth.PermTakeOrders}, Audience: auth.AudStaff})
	if got := postJSON(r, "/pin", `{"userId":"`+owner.String()+`","pin":"9999"}`); got != http.StatusForbidden {
		t.Fatalf("waiter setting the owner's PIN = %d, want 403", got)
	}
	if _, set := repo.creds[owner]; set && repo.creds[owner].PinHash != nil {
		t.Fatalf("the owner's PIN must not have been written")
	}
}

func TestSetPIN_OwnPINWithOrWithoutUserIdWorks(t *testing.T) {
	repo, svc, biz, _, waiter := twoPeople(t)
	r := pinRouter(svc, Principal{UserID: waiter, BusinessID: biz, Perms: []string{auth.PermTakeOrders}, Audience: auth.AudStaff})
	if got := postJSON(r, "/pin", `{"pin":"4321"}`); got != http.StatusOK {
		t.Fatalf("setting own PIN (no userId) = %d, want 200", got)
	}
	if repo.creds[waiter].PinHash == nil {
		t.Fatalf("own PIN should be stored")
	}
	if got := postJSON(r, "/pin", `{"userId":"`+waiter.String()+`","pin":"4322"}`); got != http.StatusOK {
		t.Fatalf("setting own PIN (explicit own userId) = %d, want 200", got)
	}
}

func TestSetPIN_OwnerMayResetAStaffPIN(t *testing.T) {
	repo, svc, biz, owner, waiter := twoPeople(t)
	r := pinRouter(svc, Principal{UserID: owner, BusinessID: biz, Perms: ownerPerms(), Audience: auth.AudOwner})
	if got := postJSON(r, "/pin", `{"userId":"`+waiter.String()+`","pin":"1357"}`); got != http.StatusOK {
		t.Fatalf("owner resetting a staff PIN = %d, want 200", got)
	}
	if repo.creds[waiter].PinHash == nil {
		t.Fatalf("staff PIN should be stored")
	}
}

func TestSetPIN_ManageStaffMayResetAStaffPIN(t *testing.T) {
	_, svc, biz, owner, waiter := twoPeople(t)
	r := pinRouter(svc, Principal{UserID: owner, BusinessID: biz, Perms: []string{auth.PermManageStaff}, Audience: auth.AudStaff})
	if got := postJSON(r, "/pin", `{"userId":"`+waiter.String()+`","pin":"1357"}`); got != http.StatusOK {
		t.Fatalf("manage-staff resetting a PIN = %d, want 200", got)
	}
}

func TestVerifyPIN_CannotProbeAColleague(t *testing.T) {
	repo, svc, biz, owner, waiter := twoPeople(t)
	// the owner has a PIN
	if r := svc.SetPIN(context.Background(), biz, PinInput{UserID: owner.String(), PIN: "2468"}); !r.IsOk() {
		t.Fatalf("setup owner PIN: %s", r.Failure().Code.Identity)
	}
	r := pinRouter(svc, Principal{UserID: waiter, BusinessID: biz, Perms: []string{auth.PermTakeOrders}, Audience: auth.AudStaff})
	for i := 0; i < 6; i++ { // more than the 5-try lock threshold
		if got := postJSON(r, "/pin/verify", `{"userId":"`+owner.String()+`","pin":"0000"}`); got != http.StatusForbidden {
			t.Fatalf("waiter probing the owner's PIN (try %d) = %d, want 403", i+1, got)
		}
	}
	if repo.creds[owner].PinFails != 0 || repo.creds[owner].PinLocked {
		t.Fatalf("the owner's PIN counter/lock must be untouched by another user's probes")
	}
}

func TestVerifyPIN_OwnPINWorks(t *testing.T) {
	_, svc, biz, _, waiter := twoPeople(t)
	if r := svc.SetPIN(context.Background(), biz, PinInput{UserID: waiter.String(), PIN: "4321"}); !r.IsOk() {
		t.Fatalf("setup PIN: %s", r.Failure().Code.Identity)
	}
	r := pinRouter(svc, Principal{UserID: waiter, BusinessID: biz, Perms: []string{auth.PermTakeOrders}, Audience: auth.AudStaff})
	if got := postJSON(r, "/pin/verify", `{"pin":"4321"}`); got != http.StatusOK {
		t.Fatalf("verifying own PIN = %d, want 200", got)
	}
	if got := postJSON(r, "/pin/verify", `{"userId":"`+waiter.String()+`","pin":"4321"}`); got != http.StatusOK {
		t.Fatalf("verifying own PIN with explicit own userId = %d, want 200", got)
	}
}

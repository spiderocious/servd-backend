package identity

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Sprint 022 stage 0 (F-001): "Disable access" must actually block sign-in. The Staff tab writes
// users.status = 'disabled' but no sign-in path used to read it.

// disableUser flips a user's status in the fake repo (what UpdateStaff{Active:false} persists).
func disableUser(repo *fakeRepo, id uuid.UUID) {
	u := repo.users[id]
	u.Status = "disabled"
	repo.users[id] = u
}

func ownerID(t *testing.T, repo *fakeRepo, email string) uuid.UUID {
	t.Helper()
	for id, u := range repo.users {
		if u.Email != nil && *u.Email == email {
			return id
		}
	}
	t.Fatalf("no user with email %s", email)
	return uuid.Nil
}

func TestLogin_DisabledMemberIsRefused(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc := newTestService(repo, otp, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)
	cs := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String()})
	if !cs.IsOk() {
		t.Fatalf("create staff: %s", cs.Failure().Code.Identity)
	}
	off := false
	if r := svc.UpdateStaff(context.Background(), biz, uuid.MustParse(cs.Value().ID), StaffUpdateInput{Active: &off}); !r.IsOk() {
		t.Fatalf("disable staff: %s", r.Failure().Code.Identity)
	}
	li := svc.Login(context.Background(), LoginInput{Email: "bola@shop.com", Code: "111111"})
	if li.IsOk() || li.Failure().Code.Identity != CodeAccessDisabled.Identity {
		t.Fatalf("disabled member login: want %s, got ok=%v %+v", CodeAccessDisabled.Identity, li.IsOk(), li.Failure())
	}
	// QA decision: a paused person's refused sign-in must not burn their one-time code.
	if otp.reinstated != 1 {
		t.Fatalf("paused login must reinstate the code once, got %d", otp.reinstated)
	}
}

func TestRefresh_DisabledAfterLoginIsRefused(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc := newTestService(repo, otp, stubProviders{})
	biz, roleID := seedBizWithRole(t, svc, repo)
	cs := svc.CreateStaff(context.Background(), biz, StaffInput{Name: "Bola", Email: "bola@shop.com", RoleID: roleID.String()})
	if !cs.IsOk() {
		t.Fatalf("create staff: %s", cs.Failure().Code.Identity)
	}
	li := svc.Login(context.Background(), LoginInput{Email: "bola@shop.com", Code: "111111"})
	if !li.IsOk() {
		t.Fatalf("login before disable: %+v", li.Failure())
	}
	disableUser(repo, uuid.MustParse(cs.Value().ID)) // owner disables them while their session is live
	rf := svc.Refresh(context.Background(), RefreshInput{RefreshToken: li.Value().Tokens.Refresh})
	if rf.IsOk() || rf.Failure().Code.Identity != CodeAccessDisabled.Identity {
		t.Fatalf("refresh after disable: want %s, got ok=%v %+v", CodeAccessDisabled.Identity, rf.IsOk(), rf.Failure())
	}
}

func TestAuthorize_DisabledMemberIsRefused(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc := newHandoffService(repo, otp, newFakeAuthCodes())
	seedOwner(t, svc, otp, "owner@shop.com")
	disableUser(repo, ownerID(t, repo, "owner@shop.com"))
	res := svc.Authorize(context.Background(), AuthorizeInput{
		Email: "owner@shop.com", Code: "111111", Target: "owner",
		RedirectURI: "https://owner.getservd.io/auth/callback", Device: DeviceInfo{IP: "1.2.3.4"},
	})
	if res.IsOk() || res.Failure().Code.Identity != CodeAccessDisabled.Identity {
		t.Fatalf("authorize disabled: want %s, got ok=%v %+v", CodeAccessDisabled.Identity, res.IsOk(), res.Failure())
	}
}

func TestExchange_MemberDisabledAfterCodeMintedIsRefused(t *testing.T) {
	repo := newFakeRepo()
	otp := &fakeOTP{code: "111111"}
	svc := newHandoffService(repo, otp, newFakeAuthCodes())
	seedOwner(t, svc, otp, "owner@shop.com")
	code := mintOwnerCode(t, svc, "1.2.3.4")
	disableUser(repo, ownerID(t, repo, "owner@shop.com")) // disabled inside the 60 s code window
	res := svc.Exchange(context.Background(), ExchangeInput{Code: code, App: "owner", Device: DeviceInfo{IP: "1.2.3.4"}})
	if res.IsOk() || res.Failure().Code.Identity != CodeAccessDisabled.Identity {
		t.Fatalf("exchange disabled: want %s, got ok=%v %+v", CodeAccessDisabled.Identity, res.IsOk(), res.Failure())
	}
}

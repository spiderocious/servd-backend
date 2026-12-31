package business

import (
	"context"
	"encoding/json"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/cosmos/denial"
	"servd/backend/internal/platform/httpx"
	"testing"
	"time"

	"servd/backend/internal/platform/audit"

	"github.com/google/uuid"
)

// fakeRepo is an in-memory Repository for service unit tests.
type fakeRepo struct {
	biz             map[uuid.UUID]BusinessRow
	branches        map[uuid.UUID]BranchRow
	areas           map[uuid.UUID]AreaRow
	devices         map[uuid.UUID]DeviceRow
	settings        map[uuid.UUID]SettingsRow
	onboarding      map[uuid.UUID]OnboardingRow
	counts          map[uuid.UUID][3]int64 // [menuGroups, tables, staff]
	sessionsRevoked map[uuid.UUID]bool     // gap c: records RevokeBusinessSessions was called
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		biz: map[uuid.UUID]BusinessRow{}, branches: map[uuid.UUID]BranchRow{},
		areas: map[uuid.UUID]AreaRow{}, devices: map[uuid.UUID]DeviceRow{},
		settings:   map[uuid.UUID]SettingsRow{},
		onboarding: map[uuid.UUID]OnboardingRow{}, counts: map[uuid.UUID][3]int64{},
		sessionsRevoked: map[uuid.UUID]bool{},
	}
}

func (f *fakeRepo) SoftDelete(ctx context.Context, id uuid.UUID, reason *string) (int64, error) {
	b, ok := f.biz[id]
	if !ok || b.Status == "deleted" {
		return 0, nil
	}
	b.Status = "deleted"
	b.DeletedReason = reason
	f.biz[id] = b
	return 1, nil
}
func (f *fakeRepo) RevokeBusinessSessions(ctx context.Context, id uuid.UUID) error {
	f.sessionsRevoked[id] = true
	return nil
}

func (f *fakeRepo) GetOnboarding(ctx context.Context, businessID uuid.UUID) (OnboardingRow, bool, error) {
	ob, ok := f.onboarding[businessID]
	return ob, ok, nil
}
func (f *fakeRepo) DismissOnboarding(ctx context.Context, businessID uuid.UUID) (OnboardingRow, error) {
	ob := OnboardingRow{BusinessID: businessID, Dismissed: true}
	f.onboarding[businessID] = ob
	return ob, nil
}
func (f *fakeRepo) SetupCounts(ctx context.Context, businessID uuid.UUID) (int64, int64, int64, error) {
	c := f.counts[businessID]
	return c[0], c[1], c[2], nil
}

func (f *fakeRepo) GetBusiness(ctx context.Context, id uuid.UUID) (BusinessRow, bool, error) {
	b, ok := f.biz[id]
	return b, ok, nil
}
func (f *fakeRepo) UpdateProfile(ctx context.Context, id uuid.UUID, name string, typ, cuisine *string, tz string, in ProfileInput) (BusinessRow, error) {
	b := f.biz[id]
	b.Name, b.Type, b.Cuisine, b.Timezone = name, typ, cuisine, tz
	b.LegalName, b.Email, b.Phone = in.LegalName, in.Email, in.Phone
	b.CacNumber, b.TaxID, b.LogoUrl = in.CACNumber, in.TaxID, in.LogoURL
	f.biz[id] = b
	return b, nil
}
func (f *fakeRepo) ListBranches(ctx context.Context, businessID uuid.UUID) ([]BranchRow, error) {
	out := []BranchRow{}
	for _, b := range f.branches {
		if b.BusinessID == businessID {
			out = append(out, b)
		}
	}
	return out, nil
}
func (f *fakeRepo) GetBranch(ctx context.Context, businessID, branchID uuid.UUID) (BranchRow, bool, error) {
	b, ok := f.branches[branchID]
	if !ok || b.BusinessID != businessID {
		return BranchRow{}, false, nil
	}
	return b, true, nil
}
func (f *fakeRepo) CreateBranch(ctx context.Context, businessID uuid.UUID, in BranchInput, isDefault bool) (BranchRow, error) {
	b := BranchRow{ID: uuid.New(), BusinessID: businessID, Name: in.Name, Address: in.Address, State: in.State, Lga: in.LGA, IsDefault: isDefault, Status: "active"}
	f.branches[b.ID] = b
	return b, nil
}
func (f *fakeRepo) UpdateBranch(ctx context.Context, businessID, branchID uuid.UUID, in BranchInput) (BranchRow, error) {
	b := f.branches[branchID]
	b.Name, b.Address, b.State, b.Lga = in.Name, in.Address, in.State, in.LGA
	f.branches[branchID] = b
	return b, nil
}
func (f *fakeRepo) ListAreas(ctx context.Context, branchID uuid.UUID) ([]AreaRow, error) {
	out := []AreaRow{}
	for _, a := range f.areas {
		if a.BranchID == branchID {
			out = append(out, a)
		}
	}
	return out, nil
}
func (f *fakeRepo) GetArea(ctx context.Context, businessID, areaID uuid.UUID) (AreaRow, bool, error) {
	a, ok := f.areas[areaID]
	if !ok || a.BusinessID != businessID {
		return AreaRow{}, false, nil
	}
	return a, true, nil
}
func (f *fakeRepo) CreateArea(ctx context.Context, businessID, branchID uuid.UUID, name string, sort int32) (AreaRow, error) {
	a := AreaRow{ID: uuid.New(), BusinessID: businessID, BranchID: branchID, Name: name, SortOrder: sort}
	f.areas[a.ID] = a
	return a, nil
}
func (f *fakeRepo) ListDevices(ctx context.Context, branchID uuid.UUID) ([]DeviceRow, error) {
	out := []DeviceRow{}
	for _, d := range f.devices {
		if d.BranchID == branchID {
			out = append(out, d)
		}
	}
	return out, nil
}
func (f *fakeRepo) GetDevice(ctx context.Context, businessID, deviceID uuid.UUID) (DeviceRow, bool, error) {
	d, ok := f.devices[deviceID]
	if !ok || d.BusinessID != businessID {
		return DeviceRow{}, false, nil
	}
	return d, true, nil
}
func (f *fakeRepo) CreateDevice(ctx context.Context, businessID, branchID uuid.UUID, kind, label string) (DeviceRow, error) {
	d := DeviceRow{ID: uuid.New(), BusinessID: businessID, BranchID: branchID, Kind: kind, Label: label}
	f.devices[d.ID] = d
	return d, nil
}
func (f *fakeRepo) SetDeviceLocked(ctx context.Context, deviceID uuid.UUID, locked bool) error {
	d := f.devices[deviceID]
	d.Locked = locked
	f.devices[deviceID] = d
	return nil
}
func (f *fakeRepo) GetSettings(ctx context.Context, businessID uuid.UUID) (SettingsRow, bool, error) {
	s, ok := f.settings[businessID]
	return s, ok, nil
}
func (f *fakeRepo) UpsertSettings(ctx context.Context, businessID uuid.UUID, settingsJSON string) (SettingsRow, error) {
	s := SettingsRow{BusinessID: businessID, Settings: settingsJSON, UpdatedAt: time.Now()}
	f.settings[businessID] = s
	return s, nil
}

// seedBiz creates a business + default branch, returning their ids.
func seedBiz(f *fakeRepo) (uuid.UUID, uuid.UUID) {
	bizID := uuid.New()
	f.biz[bizID] = BusinessRow{ID: bizID, Name: "Jollof Palace", Slug: "jollof", Status: "active", Timezone: "Africa/Lagos", Currency: "NGN"}
	br := BranchRow{ID: uuid.New(), BusinessID: bizID, Name: "Main", IsDefault: true, Status: "active"}
	f.branches[br.ID] = br
	return bizID, br.ID
}

func TestGetBusiness(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	svc := NewService(f, nil)
	r := svc.GetBusiness(context.Background(), bizID)
	if !r.IsOk() || r.Value().Name != "Jollof Palace" {
		t.Fatalf("want business, got %+v", r)
	}
	// unknown business → not found
	r2 := svc.GetBusiness(context.Background(), uuid.New())
	if r2.IsOk() || r2.Failure().Code.Identity != CodeNotFound.Identity {
		t.Fatalf("want not-found, got %+v", r2)
	}
}

func TestUpdateProfile_Validation(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	svc := NewService(f, nil)
	r := svc.UpdateProfile(context.Background(), bizID, ProfileInput{Name: "", Timezone: ""}, nil)
	if r.IsOk() || r.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("want validation, got %+v", r)
	}
	ok := svc.UpdateProfile(context.Background(), bizID, ProfileInput{Name: "New Name", Timezone: "Africa/Lagos"}, nil)
	if !ok.IsOk() || ok.Value().Name != "New Name" {
		t.Fatalf("update should succeed: %+v", ok)
	}
}

// TestUpdateProfile_PersistsCuisine is the FLAG-09 regression: cuisine now has a home on the
// business profile and must round-trip through the update.
func TestUpdateProfile_PersistsCuisine(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	svc := NewService(f, nil)
	typ, cuisine := "fast-casual", "West African"
	r := svc.UpdateProfile(context.Background(), bizID, ProfileInput{
		Name: "Jollof Palace", Type: &typ, Cuisine: &cuisine, Timezone: "Africa/Lagos",
	}, nil)
	if !r.IsOk() {
		t.Fatalf("update should succeed: %+v", r)
	}
	if r.Value().Cuisine == nil || *r.Value().Cuisine != "West African" {
		t.Fatalf("cuisine should round-trip, got %v", r.Value().Cuisine)
	}
	if r.Value().Type == nil || *r.Value().Type != "fast-casual" {
		t.Fatalf("type should still round-trip alongside cuisine, got %v", r.Value().Type)
	}
}

func TestCreateArea_TenantGuard(t *testing.T) {
	f := newFakeRepo()
	bizID, branchID := seedBiz(f)
	svc := NewService(f, nil)
	// area under own branch → ok
	ok := svc.CreateArea(context.Background(), bizID, AreaInput{BranchID: branchID.String(), Name: "Patio", SortOrder: 1})
	if !ok.IsOk() {
		t.Fatalf("create area: %+v", ok.Failure())
	}
	// area under a branch from ANOTHER business → branch-not-found (no cross-tenant write)
	otherBranch := uuid.New()
	f.branches[otherBranch] = BranchRow{ID: otherBranch, BusinessID: uuid.New(), Name: "Other"}
	bad := svc.CreateArea(context.Background(), bizID, AreaInput{BranchID: otherBranch.String(), Name: "X"})
	if bad.IsOk() || bad.Failure().Code.Identity != CodeBranchNotFound.Identity {
		t.Fatalf("cross-tenant area must be rejected, got %+v", bad)
	}
}

func TestDeviceLockLifecycle(t *testing.T) {
	f := newFakeRepo()
	bizID, branchID := seedBiz(f)
	svc := NewService(f, nil)
	// an invalid kind is a clean validation failure, not a DB CHECK → 500
	badKind := svc.CreateDevice(context.Background(), bizID, DeviceInput{BranchID: branchID.String(), Kind: "pos", Label: "x"})
	if badKind.IsOk() || badKind.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("invalid device kind should be a validation failure, got %+v", badKind)
	}
	dev := svc.CreateDevice(context.Background(), bizID, DeviceInput{BranchID: branchID.String(), Kind: "register", Label: "Till 1"})
	if !dev.IsOk() {
		t.Fatalf("create device: %+v", dev.Failure())
	}
	devID, _ := parseID(dev.Value().ID)
	lk := svc.SetDeviceLocked(context.Background(), bizID, devID, true)
	if !lk.IsOk() || !lk.Value().Locked {
		t.Fatalf("lock device: %+v", lk)
	}
	// locking a device from another tenant → not found
	bad := svc.SetDeviceLocked(context.Background(), uuid.New(), devID, true)
	if bad.IsOk() || bad.Failure().Code.Identity != CodeDeviceNotFound.Identity {
		t.Fatalf("cross-tenant lock must fail, got %+v", bad)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	svc := NewService(f, nil)
	// #30 — empty settings → the FULL default preference set (not an empty {}), so the FE always
	// renders a complete form.
	g := svc.GetSettings(context.Background(), bizID)
	if !g.IsOk() {
		t.Fatalf("get settings: %+v", g.Failure())
	}
	var def map[string]any
	if err := json.Unmarshal(g.Value().Settings, &def); err != nil {
		t.Fatalf("defaults not an object: %v", err)
	}
	if def["autoAccept"] != false || def["defaultTip"] != float64(10) || def["prepTime"] != "20 mins" {
		t.Fatalf("defaults wrong: %+v", def)
	}
	// invalid (array) rejected
	bad := svc.UpdateSettings(context.Background(), bizID, json.RawMessage(`[1,2,3]`), nil)
	if bad.IsOk() || bad.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("array settings must be rejected, got %+v", bad)
	}
	// a partial update: known fields applied, unknown keys dropped, missing keys keep defaults
	ok := svc.UpdateSettings(context.Background(), bizID, json.RawMessage(`{"autoAccept":true,"prepTime":"30 mins","defaultTip":15,"bogusKey":"ignored"}`), nil)
	if !ok.IsOk() {
		t.Fatalf("update settings: %+v", ok.Failure())
	}
	back := svc.GetSettings(context.Background(), bizID)
	var m map[string]any
	if err := json.Unmarshal(back.Value().Settings, &m); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if m["autoAccept"] != true || m["prepTime"] != "30 mins" || m["defaultTip"] != float64(15) {
		t.Fatalf("applied fields wrong: %+v", m)
	}
	if _, present := m["bogusKey"]; present {
		t.Fatal("unknown key must be dropped by the typed schema")
	}
	if m["showSoldOut"] != true { // untouched default preserved
		t.Fatalf("default for an unsent field lost: %+v", m)
	}

	// the behavioural projection reads the typed fields
	bp, err := svc.Preferences(context.Background(), bizID)
	if err != nil {
		t.Fatalf("preferences: %v", err)
	}
	if !bp.AutoAccept || bp.TargetPrepMinutes != 30 || bp.DefaultTipPercent != 15 {
		t.Fatalf("behaviour prefs wrong: %+v", bp)
	}
}

// #29 — the three tax-display booleans round-trip through the typed schema and reach the behavioural
// projection (guest menu reads ShowPricesWithTaxIncluded; receipts read the other two).
func TestPreferences_TaxDisplayBooleans(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	svc := NewService(f, nil)
	// default: all off
	bp0, _ := svc.Preferences(context.Background(), bizID)
	if bp0.ShowPricesWithTaxIncluded || bp0.RoundTaxToNearestNaira || bp0.PrintTaxNumbersOnReceipts {
		t.Fatalf("tax booleans must default off: %+v", bp0)
	}
	r := svc.UpdateSettings(context.Background(), bizID, json.RawMessage(`{"showPricesWithTaxIncluded":true,"roundTaxToNearestNaira":true,"printTaxNumbersOnReceipts":true}`), nil)
	if !r.IsOk() {
		t.Fatalf("update: %+v", r.Failure())
	}
	bp, _ := svc.Preferences(context.Background(), bizID)
	if !bp.ShowPricesWithTaxIncluded || !bp.RoundTaxToNearestNaira || !bp.PrintTaxNumbersOnReceipts {
		t.Fatalf("tax booleans not persisted: %+v", bp)
	}
}

func TestPreferences_InvalidTipClampedAndDefaults(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	svc := NewService(f, nil)
	// an out-of-range tip + blank prep get normalised
	r := svc.UpdateSettings(context.Background(), bizID, json.RawMessage(`{"defaultTip":99,"prepTime":"","lateAfter":""}`), nil)
	if !r.IsOk() {
		t.Fatalf("update: %+v", r.Failure())
	}
	bp, _ := svc.Preferences(context.Background(), bizID)
	if bp.DefaultTipPercent != 10 {
		t.Fatalf("invalid tip must clamp to 10, got %d", bp.DefaultTipPercent)
	}
	if bp.TargetPrepMinutes != 20 || bp.LateAfterMinutes != 25 {
		t.Fatalf("blank prep/late must fall back: prep=%d late=%d", bp.TargetPrepMinutes, bp.LateAfterMinutes)
	}
}

// Preferences on a business with nothing saved returns the complete defaults (no error, no empty set).
func TestPreferences_DefaultsWhenUnsaved(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	bp, err := NewService(f, nil).Preferences(context.Background(), bizID)
	if err != nil {
		t.Fatalf("preferences: %v", err)
	}
	if bp.AutoAccept || !bp.TipsEnabled || bp.DefaultTipPercent != 10 || bp.TargetPrepMinutes != 20 {
		t.Fatalf("unsaved defaults wrong: %+v", bp)
	}
}

func TestBranchExists_Seam(t *testing.T) {
	f := newFakeRepo()
	bizID, branchID := seedBiz(f)
	svc := NewService(f, nil)
	if ok, _ := svc.BranchExists(context.Background(), bizID, branchID); !ok {
		t.Fatal("own branch should exist")
	}
	if ok, _ := svc.BranchExists(context.Background(), uuid.New(), branchID); ok {
		t.Fatal("branch must not exist for another tenant")
	}
}

// --- #14 owner audit log ---

// fakeAudit records the Query it was asked, and returns a canned event list. It lets the test assert
// the CRITICAL property: the service forces the caller's business id onto the query (tenant isolation).
type fakeAudit struct {
	gotQuery audit.Query
	events   []audit.Event
}

func (f *fakeAudit) List(ctx context.Context, q audit.Query) ([]audit.Event, error) {
	f.gotQuery = q
	return f.events, nil
}

func TestListAudit_ForcesCallerBusinessAndMaps(t *testing.T) {
	biz := uuid.New()
	fa := &fakeAudit{events: []audit.Event{
		{ID: "e1", BusinessID: biz.String(), Actor: audit.Actor{UserID: "u1", Role: "manager"},
			Action: audit.ActionRefundIssued, Where: "register·Lekki", At: time.Now().UTC(),
			Details: map[string]any{"amountMinor": int64(50000)}},
	}}
	svc := NewService(newFakeRepo(), fa)

	res := svc.ListAudit(context.Background(), biz, AuditQuery{Action: "refund_issued", Limit: 50})
	if !res.IsOk() {
		t.Fatalf("list audit failed: %+v", res.Failure())
	}
	// tenant isolation: the service MUST force the caller's business id onto the query.
	if fa.gotQuery.BusinessID != biz.String() {
		t.Fatalf("audit query must be scoped to the caller's business, got %q", fa.gotQuery.BusinessID)
	}
	if fa.gotQuery.Action != "refund_issued" || fa.gotQuery.Limit != 50 {
		t.Fatalf("filters not passed through: %+v", fa.gotQuery)
	}
	rows := res.Value()
	if len(rows) != 1 || rows[0].ActorID != "u1" || rows[0].Action != "refund_issued" || rows[0].Where != "register·Lekki" {
		t.Fatalf("event not mapped to view correctly: %+v", rows)
	}
	if res.SuccessCode().Identity != CodeAuditList.Identity {
		t.Fatalf("want %s, got %s", CodeAuditList.Identity, res.SuccessCode().Identity)
	}
}

// TestListAudit_UnwiredIsServerFault: if the audit reader wasn't configured, the endpoint fails loud
// (server fault) rather than panicking on a nil reader.
func TestListAudit_UnwiredIsServerFault(t *testing.T) {
	svc := NewService(newFakeRepo(), nil)
	res := svc.ListAudit(context.Background(), uuid.New(), AuditQuery{})
	if res.IsOk() || res.Failure().Code.Identity != CodePersist.Identity {
		t.Fatalf("want a server-fault when audit is unwired, got %+v", res)
	}
}

// --- #28 onboarding / setup-progress ---

// TestOnboarding_DerivesStepsFromRealSignals: step done-ness comes from logo_url + live counts, not a
// stored guess. Here: logo set + menu exists (done), tables/staff absent (not done) → 2/4.
func TestOnboarding_DerivesStepsFromRealSignals(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	logo := "https://cdn.example/logo.png"
	b := f.biz[bizID]
	b.LogoUrl = &logo
	f.biz[bizID] = b
	f.counts[bizID] = [3]int64{2, 0, 0} // 2 menu groups, 0 tables, 0 staff

	res := svc28(f).GetOnboarding(context.Background(), bizID)
	if !res.IsOk() {
		t.Fatalf("get onboarding failed: %+v", res.Failure())
	}
	v := res.Value()
	want := map[string]bool{"logo": true, "menu": true, "tables": false, "staff": false}
	for _, s := range v.Steps {
		if s.Done != want[s.ID] {
			t.Fatalf("step %s done=%v, want %v", s.ID, s.Done, want[s.ID])
		}
	}
	if v.CompletedCount != 2 || v.Total != 4 || v.Dismissed {
		t.Fatalf("want 2/4 not-dismissed, got %d/%d dismissed=%v", v.CompletedCount, v.Total, v.Dismissed)
	}
	if res.SuccessCode().Identity != CodeOnboarding.Identity {
		t.Fatalf("want %s, got %s", CodeOnboarding.Identity, res.SuccessCode().Identity)
	}
}

// TestOnboarding_LogoBlankIsNotDone: a present-but-blank logo_url must not count as done (the old
// bug was a hardcoded true; empty string is still "no logo").
func TestOnboarding_LogoBlankIsNotDone(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	blank := "  "
	b := f.biz[bizID]
	b.LogoUrl = &blank
	f.biz[bizID] = b

	v := svc28(f).GetOnboarding(context.Background(), bizID).Value()
	for _, s := range v.Steps {
		if s.ID == "logo" && s.Done {
			t.Fatal("blank logo_url must not count the logo step as done")
		}
	}
}

// TestOnboarding_Dismiss: dismissing persists and the returned view reflects it.
func TestOnboarding_Dismiss(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	svc := svc28(f)

	if svc.GetOnboarding(context.Background(), bizID).Value().Dismissed {
		t.Fatal("should start not dismissed")
	}
	res := svc.DismissOnboarding(context.Background(), bizID)
	if !res.IsOk() || !res.Value().Dismissed {
		t.Fatalf("dismiss should return dismissed:true, got %+v", res.Value())
	}
	if !svc.GetOnboarding(context.Background(), bizID).Value().Dismissed {
		t.Fatal("dismissal should persist")
	}
}

// svc28 builds a service with no audit reader (onboarding doesn't use it).
func svc28(f *fakeRepo) *service { return NewService(f, nil) }

// --- gap c: account soft-delete ---

func TestDeleteAccount_RequiresMatchingName(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f) // "Jollof Palace"
	svc := NewService(f, nil)

	// wrong name → rejected, nothing deleted, no sessions revoked
	r := svc.DeleteAccount(context.Background(), bizID, DeleteAccountInput{ConfirmName: "Wrong Name"})
	if r.IsOk() || r.Failure().Code.Identity != CodeConfirmNameMismatch.Identity {
		t.Fatalf("want confirm-name-mismatch, got %+v", r)
	}
	if f.biz[bizID].Status != "active" {
		t.Fatal("business must NOT be deleted on a name mismatch")
	}
	if f.sessionsRevoked[bizID] {
		t.Fatal("sessions must NOT be revoked on a name mismatch")
	}
}

func TestDeleteAccount_HappyPathSoftDeletesAndRevokes(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	svc := NewService(f, nil)

	// name match is trim + case-insensitive
	r := svc.DeleteAccount(context.Background(), bizID, DeleteAccountInput{ConfirmName: "  jollof palace ", Reason: "closing down"})
	if !r.IsOk() || r.SuccessCode().Identity != CodeAccountDeleted.Identity {
		t.Fatalf("delete failed: %+v", r)
	}
	if f.biz[bizID].Status != "deleted" {
		t.Fatalf("business should be soft-deleted, status=%q", f.biz[bizID].Status)
	}
	if f.biz[bizID].DeletedReason == nil || *f.biz[bizID].DeletedReason != "closing down" {
		t.Fatalf("reason not stored: %+v", f.biz[bizID].DeletedReason)
	}
	if !f.sessionsRevoked[bizID] {
		t.Fatal("tenant sessions must be revoked on delete")
	}
}

func TestDeleteAccount_AlreadyDeleted(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	svc := NewService(f, nil)
	first := svc.DeleteAccount(context.Background(), bizID, DeleteAccountInput{ConfirmName: "Jollof Palace"})
	if !first.IsOk() {
		t.Fatalf("first delete should succeed: %+v", first)
	}
	// a second delete → already-deleted (before the name check even matters)
	second := svc.DeleteAccount(context.Background(), bizID, DeleteAccountInput{ConfirmName: "Jollof Palace"})
	if second.IsOk() || second.Failure().Code.Identity != CodeAlreadyDeleted.Identity {
		t.Fatalf("want already-deleted, got %+v", second)
	}
}

func TestDeleteAccount_NotFound(t *testing.T) {
	svc := NewService(newFakeRepo(), nil)
	r := svc.DeleteAccount(context.Background(), uuid.New(), DeleteAccountInput{ConfirmName: "x"})
	if r.IsOk() || r.Failure().Code.Identity != CodeNotFound.Identity {
		t.Fatalf("want not-found, got %+v", r)
	}
}

func TestUpdateSettings_NeedsThePermissionOfEachChangedGroup(t *testing.T) {
	svc := NewService(newFakeRepo(), nil)
	bizID := uuid.New()
	onlyKitchen := func(p catalogue.Perm) (httpx.Failure, bool) {
		if p == catalogue.PermOrgSettingsKitchenEdit {
			return httpx.Failure{}, true
		}
		return httpx.NewFailure(denial.Code(p)), false
	}
	// kitchen group changed, caller may edit kitchen: ok
	if r := svc.UpdateSettings(context.Background(), bizID, json.RawMessage(`{"autoAccept":true}`), onlyKitchen); !r.IsOk() {
		t.Fatalf("kitchen change by a kitchen editor should save, got %+v", r.Failure())
	}
	// guest-menu group changed, caller may not: refused with that permission's own code
	r := svc.UpdateSettings(context.Background(), bizID, json.RawMessage(`{"autoAccept":true,"defaultTip":15}`), onlyKitchen)
	if r.IsOk() || r.Failure().Code.Identity != denial.Code(catalogue.PermOrgSettingsGuestMenuEdit).Identity {
		t.Fatalf("guest-menu change without its permission must be refused, got %+v", r)
	}
}

// Profile: each group of fields needs its own permission, checked only for what changed.
func TestUpdateProfile_PerGroupPermissions(t *testing.T) {
	f := newFakeRepo()
	svc := NewService(f, nil)
	bizID := uuid.New()
	only := func(allow catalogue.Perm) func(catalogue.Perm) (httpx.Failure, bool) {
		return func(p catalogue.Perm) (httpx.Failure, bool) {
			if p == allow {
				return httpx.Failure{}, true
			}
			return httpx.NewFailure(denial.Code(p)), false
		}
	}
	base := ProfileInput{Name: "Cafe", Timezone: "Africa/Lagos"}
	if r := svc.UpdateProfile(context.Background(), bizID, base, nil); !r.IsOk() {
		t.Fatalf("seed profile: %+v", r.Failure())
	}
	logo := "https://x/logo.png"
	withLogo := base
	withLogo.LogoURL = &logo
	if r := svc.UpdateProfile(context.Background(), bizID, withLogo, only(catalogue.PermOrgProfileEdit)); r.IsOk() || r.Failure().Code.Identity != denial.Code(catalogue.PermOrgLogoChange).Identity {
		t.Fatalf("changing the logo needs org.logo.change, got %+v", r)
	}
	if r := svc.UpdateProfile(context.Background(), bizID, withLogo, only(catalogue.PermOrgLogoChange)); !r.IsOk() {
		t.Fatalf("a logo editor may change the logo: %+v", r.Failure())
	}
	legal := "Cafe Ltd"
	withLegal := withLogo
	withLegal.LegalName = &legal
	if r := svc.UpdateProfile(context.Background(), bizID, withLegal, only(catalogue.PermOrgLogoChange)); r.IsOk() || r.Failure().Code.Identity != denial.Code(catalogue.PermOrgLegalEdit).Identity {
		t.Fatalf("changing legal details needs org.legal.edit, got %+v", r)
	}
	// nothing changed: no permission needed beyond reaching the route
	if r := svc.UpdateProfile(context.Background(), bizID, withLogo, only(catalogue.PermOrgLogoChange)); !r.IsOk() {
		t.Fatalf("an unchanged save should pass, got %+v", r.Failure())
	}
}

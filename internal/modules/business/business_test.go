package business

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

// fakeRepo is an in-memory Repository for service unit tests.
type fakeRepo struct {
	biz      map[uuid.UUID]BusinessRow
	branches map[uuid.UUID]BranchRow
	areas    map[uuid.UUID]AreaRow
	devices  map[uuid.UUID]DeviceRow
	settings map[uuid.UUID]SettingsRow
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		biz: map[uuid.UUID]BusinessRow{}, branches: map[uuid.UUID]BranchRow{},
		areas: map[uuid.UUID]AreaRow{}, devices: map[uuid.UUID]DeviceRow{},
		settings: map[uuid.UUID]SettingsRow{},
	}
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
	svc := NewService(f)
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
	svc := NewService(f)
	r := svc.UpdateProfile(context.Background(), bizID, ProfileInput{Name: "", Timezone: ""})
	if r.IsOk() || r.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("want validation, got %+v", r)
	}
	ok := svc.UpdateProfile(context.Background(), bizID, ProfileInput{Name: "New Name", Timezone: "Africa/Lagos"})
	if !ok.IsOk() || ok.Value().Name != "New Name" {
		t.Fatalf("update should succeed: %+v", ok)
	}
}

// TestUpdateProfile_PersistsCuisine is the FLAG-09 regression: cuisine now has a home on the
// business profile and must round-trip through the update.
func TestUpdateProfile_PersistsCuisine(t *testing.T) {
	f := newFakeRepo()
	bizID, _ := seedBiz(f)
	svc := NewService(f)
	typ, cuisine := "fast-casual", "West African"
	r := svc.UpdateProfile(context.Background(), bizID, ProfileInput{
		Name: "Jollof Palace", Type: &typ, Cuisine: &cuisine, Timezone: "Africa/Lagos",
	})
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
	svc := NewService(f)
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
	svc := NewService(f)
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
	svc := NewService(f)
	// empty settings → "{}" not 404
	g := svc.GetSettings(context.Background(), bizID)
	if !g.IsOk() || string(g.Value().Settings) != "{}" {
		t.Fatalf("empty settings should be {}: %+v", g)
	}
	// invalid (array) rejected
	bad := svc.UpdateSettings(context.Background(), bizID, json.RawMessage(`[1,2,3]`))
	if bad.IsOk() || bad.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("array settings must be rejected, got %+v", bad)
	}
	// valid object stored + read back
	ok := svc.UpdateSettings(context.Background(), bizID, json.RawMessage(`{"serviceCharge":0.1,"autoAccept":true}`))
	if !ok.IsOk() {
		t.Fatalf("update settings: %+v", ok.Failure())
	}
	back := svc.GetSettings(context.Background(), bizID)
	var m map[string]any
	if err := json.Unmarshal(back.Value().Settings, &m); err != nil || m["autoAccept"] != true {
		t.Fatalf("settings not persisted: %v %v", m, err)
	}
}

func TestBranchExists_Seam(t *testing.T) {
	f := newFakeRepo()
	bizID, branchID := seedBiz(f)
	svc := NewService(f)
	if ok, _ := svc.BranchExists(context.Background(), bizID, branchID); !ok {
		t.Fatal("own branch should exist")
	}
	if ok, _ := svc.BranchExists(context.Background(), uuid.New(), branchID); ok {
		t.Fatal("branch must not exist for another tenant")
	}
}

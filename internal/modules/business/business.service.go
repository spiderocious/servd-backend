package business

import (
	"context"
	"encoding/json"
	"strings"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// service is the business module's logic (RFC §3c). Typed in, ServiceResult out; never sees gin.
// Every query is tenant-scoped by the businessID taken from the caller's token — a resource that
// belongs to another tenant simply isn't found here (no enumeration), which is the safe default.
type service struct {
	repo Repository
}

// NewService assembles the business service.
func NewService(repo Repository) *service { return &service{repo: repo} }

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// --- profile ---

func (s *service) GetBusiness(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BusinessView] {
	row, found, err := s.repo.GetBusiness(ctx, businessID)
	if err != nil {
		return persist[BusinessView]("get business", err)
	}
	if !found {
		return fail[BusinessView](CodeNotFound)
	}
	return httpx.Ok(toBusinessView(row), CodeProfile)
}

func (s *service) UpdateProfile(ctx context.Context, businessID uuid.UUID, in ProfileInput) httpx.ServiceResult[BusinessView] {
	name := strings.TrimSpace(in.Name)
	tz := strings.TrimSpace(in.Timezone)
	f := map[string]string{}
	if name == "" {
		f["name"] = "required"
	}
	if tz == "" {
		f["timezone"] = "required"
	}
	if len(f) > 0 {
		return failFields[BusinessView](CodeValidation, f)
	}
	// Normalise the optional #6 fields: blank → nil (clear). The repo sets them to the value sent.
	in.LegalName, in.Email, in.Phone = trimPtr(in.LegalName), trimPtr(in.Email), trimPtr(in.Phone)
	in.CACNumber, in.TaxID, in.LogoURL = trimPtr(in.CACNumber), trimPtr(in.TaxID), trimPtr(in.LogoURL)
	row, err := s.repo.UpdateProfile(ctx, businessID, name, trimPtr(in.Type), trimPtr(in.Cuisine), tz, in)
	if err != nil {
		return persist[BusinessView]("update profile", err)
	}
	return httpx.Ok(toBusinessView(row), CodeProfileSaved)
}

// --- branches ---

func (s *service) ListBranches(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]BranchView] {
	rows, err := s.repo.ListBranches(ctx, businessID)
	if err != nil {
		return persist[[]BranchView]("list branches", err)
	}
	out := make([]BranchView, 0, len(rows))
	for _, b := range rows {
		out = append(out, toBranchView(b))
	}
	return httpx.Ok(out, CodeBranches)
}

func (s *service) CreateBranch(ctx context.Context, businessID uuid.UUID, in BranchInput) httpx.ServiceResult[BranchView] {
	if strings.TrimSpace(in.Name) == "" {
		return failFields[BranchView](CodeValidation, map[string]string{"name": "required"})
	}
	in.Name = strings.TrimSpace(in.Name)
	row, err := s.repo.CreateBranch(ctx, businessID, in, false) // only signup creates the default branch
	if err != nil {
		return persist[BranchView]("create branch", err)
	}
	return httpx.Ok(toBranchView(row), CodeBranchSaved)
}

func (s *service) UpdateBranch(ctx context.Context, businessID, branchID uuid.UUID, in BranchInput) httpx.ServiceResult[BranchView] {
	if strings.TrimSpace(in.Name) == "" {
		return failFields[BranchView](CodeValidation, map[string]string{"name": "required"})
	}
	if _, found, err := s.repo.GetBranch(ctx, businessID, branchID); err != nil {
		return persist[BranchView]("get branch", err)
	} else if !found {
		return fail[BranchView](CodeBranchNotFound)
	}
	in.Name = strings.TrimSpace(in.Name)
	row, err := s.repo.UpdateBranch(ctx, businessID, branchID, in)
	if err != nil {
		return persist[BranchView]("update branch", err)
	}
	return httpx.Ok(toBranchView(row), CodeBranchUpdated)
}

// --- areas ---

func (s *service) ListAreas(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]AreaView] {
	if _, found, err := s.repo.GetBranch(ctx, businessID, branchID); err != nil {
		return persist[[]AreaView]("get branch", err)
	} else if !found {
		return fail[[]AreaView](CodeBranchNotFound)
	}
	rows, err := s.repo.ListAreas(ctx, branchID)
	if err != nil {
		return persist[[]AreaView]("list areas", err)
	}
	out := make([]AreaView, 0, len(rows))
	for _, a := range rows {
		out = append(out, toAreaView(a))
	}
	return httpx.Ok(out, CodeAreas)
}

func (s *service) CreateArea(ctx context.Context, businessID uuid.UUID, in AreaInput) httpx.ServiceResult[AreaView] {
	branchID, ok := parseID(in.BranchID)
	if !ok || strings.TrimSpace(in.Name) == "" {
		return failFields[AreaView](CodeValidation, map[string]string{"name": "name and a valid branchId are required"})
	}
	// tenant guard: the branch must belong to this business.
	if _, found, err := s.repo.GetBranch(ctx, businessID, branchID); err != nil {
		return persist[AreaView]("get branch", err)
	} else if !found {
		return fail[AreaView](CodeBranchNotFound)
	}
	row, err := s.repo.CreateArea(ctx, businessID, branchID, strings.TrimSpace(in.Name), in.SortOrder)
	if err != nil {
		return persist[AreaView]("create area", err)
	}
	return httpx.Ok(toAreaView(row), CodeAreaSaved)
}

// --- devices ---

func (s *service) ListDevices(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]DeviceView] {
	if _, found, err := s.repo.GetBranch(ctx, businessID, branchID); err != nil {
		return persist[[]DeviceView]("get branch", err)
	} else if !found {
		return fail[[]DeviceView](CodeBranchNotFound)
	}
	rows, err := s.repo.ListDevices(ctx, branchID)
	if err != nil {
		return persist[[]DeviceView]("list devices", err)
	}
	out := make([]DeviceView, 0, len(rows))
	for _, d := range rows {
		out = append(out, toDeviceView(d))
	}
	return httpx.Ok(out, CodeDevices)
}

// validDeviceKinds mirrors the devices.kind CHECK constraint in the schema (migration 000002).
// Validating here turns a bad kind into a clean 422 instead of a DB CHECK violation surfacing as
// a 500. The schema stays the single source of truth; this list must track it.
var validDeviceKinds = map[string]bool{"kitchen": true, "register": true}

func (s *service) CreateDevice(ctx context.Context, businessID uuid.UUID, in DeviceInput) httpx.ServiceResult[DeviceView] {
	branchID, ok := parseID(in.BranchID)
	kind := strings.TrimSpace(in.Kind)
	if !ok || kind == "" || strings.TrimSpace(in.Label) == "" {
		return failFields[DeviceView](CodeValidation, map[string]string{"device": "branchId, kind and label are required"})
	}
	if !validDeviceKinds[kind] {
		return failFields[DeviceView](CodeValidation, map[string]string{"kind": "must be one of: kitchen, register"})
	}
	if _, found, err := s.repo.GetBranch(ctx, businessID, branchID); err != nil {
		return persist[DeviceView]("get branch", err)
	} else if !found {
		return fail[DeviceView](CodeBranchNotFound)
	}
	row, err := s.repo.CreateDevice(ctx, businessID, branchID, kind, strings.TrimSpace(in.Label))
	if err != nil {
		return persist[DeviceView]("create device", err)
	}
	return httpx.Ok(toDeviceView(row), CodeDeviceSaved)
}

func (s *service) SetDeviceLocked(ctx context.Context, businessID, deviceID uuid.UUID, locked bool) httpx.ServiceResult[DeviceView] {
	dev, found, err := s.repo.GetDevice(ctx, businessID, deviceID)
	if err != nil {
		return persist[DeviceView]("get device", err)
	}
	if !found {
		return fail[DeviceView](CodeDeviceNotFound)
	}
	if err := s.repo.SetDeviceLocked(ctx, deviceID, locked); err != nil {
		return persist[DeviceView]("set device locked", err)
	}
	dev.Locked = locked
	return httpx.Ok(toDeviceView(dev), CodeDeviceLocked)
}

// --- settings (opaque jsonb blob the owner app owns the shape of) ---

func (s *service) GetSettings(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[SettingsView] {
	row, found, err := s.repo.GetSettings(ctx, businessID)
	if err != nil {
		return persist[SettingsView]("get settings", err)
	}
	if !found {
		// no settings yet → return an empty object, not a 404 (settings always conceptually exist)
		return httpx.Ok(SettingsView{BusinessID: businessID.String(), Settings: json.RawMessage("{}")}, CodeSettings)
	}
	return httpx.Ok(toSettingsView(row), CodeSettings)
}

func (s *service) UpdateSettings(ctx context.Context, businessID uuid.UUID, raw json.RawMessage) httpx.ServiceResult[SettingsView] {
	if len(raw) == 0 || !json.Valid(raw) {
		return failFields[SettingsView](CodeValidation, map[string]string{"settings": "a valid JSON object is required"})
	}
	// must be an object, not an array/scalar
	var probe map[string]any
	if err := json.Unmarshal(raw, &probe); err != nil {
		return failFields[SettingsView](CodeValidation, map[string]string{"settings": "must be a JSON object"})
	}
	row, err := s.repo.UpsertSettings(ctx, businessID, string(raw))
	if err != nil {
		return persist[SettingsView]("upsert settings", err)
	}
	return httpx.Ok(toSettingsView(row), CodeSettingsSaved)
}

// --- cross-module seam ---

func (s *service) BranchExists(ctx context.Context, businessID, branchID uuid.UUID) (bool, error) {
	_, found, err := s.repo.GetBranch(ctx, businessID, branchID)
	return found, err
}

// trimPtr trims an optional string, returning nil for an empty/blank one.
func trimPtr(p *string) *string {
	if p == nil {
		return nil
	}
	t := strings.TrimSpace(*p)
	if t == "" {
		return nil
	}
	return &t
}

var _ Service = (*service)(nil)

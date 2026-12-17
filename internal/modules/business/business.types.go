package business

import (
	"encoding/json"
	"time"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
)

// --- row aliases over sqlc-generated rows ---
type (
	BusinessRow = db.Business
	BranchRow   = db.Branch
	AreaRow     = db.Area
	DeviceRow   = db.Device
	SettingsRow = db.BusinessSetting
)

// --- wire requests ---

type ProfileInput struct {
	Name     string  `json:"name"`
	Type     *string `json:"type"`
	Cuisine  *string `json:"cuisine"` // FLAG-09: restaurant cuisine captured at onboarding
	Timezone string  `json:"timezone"`
}

type BranchInput struct {
	Name    string  `json:"name"`
	Address *string `json:"address"`
	State   *string `json:"state"`
	LGA     *string `json:"lga"`
}

type AreaInput struct {
	BranchID  string `json:"branchId"`
	Name      string `json:"name"`
	SortOrder int32  `json:"sortOrder"`
}

type DeviceInput struct {
	BranchID string `json:"branchId"`
	Kind     string `json:"kind"` // "kitchen" | "register" (matches the devices.kind CHECK)
	Label    string `json:"label"`
}

type DeviceLockInput struct {
	Locked bool `json:"locked"`
}

// --- wire responses ---

type BusinessView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Slug      string    `json:"slug"`
	Type      *string   `json:"type"`
	Cuisine   *string   `json:"cuisine"`
	Status    string    `json:"status"`
	Timezone  string    `json:"timezone"`
	Currency  string    `json:"currency"`
	CreatedAt time.Time `json:"createdAt"`
}

type BranchView struct {
	ID         string    `json:"id"`
	BusinessID string    `json:"businessId"`
	Name       string    `json:"name"`
	Address    *string   `json:"address"`
	State      *string   `json:"state"`
	LGA        *string   `json:"lga"`
	IsDefault  bool      `json:"isDefault"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"createdAt"`
}

type AreaView struct {
	ID        string `json:"id"`
	BranchID  string `json:"branchId"`
	Name      string `json:"name"`
	SortOrder int32  `json:"sortOrder"`
}

type DeviceView struct {
	ID         string     `json:"id"`
	BranchID   string     `json:"branchId"`
	Kind       string     `json:"kind"`
	Label      string     `json:"label"`
	Locked     bool       `json:"locked"`
	LastSeenAt *time.Time `json:"lastSeenAt"`
}

type SettingsView struct {
	BusinessID string          `json:"businessId"`
	Settings   json.RawMessage `json:"settings"`
	UpdatedAt  time.Time       `json:"updatedAt"`
}

// --- mappers ---

func toBusinessView(b BusinessRow) BusinessView {
	return BusinessView{
		ID: b.ID.String(), Name: b.Name, Slug: b.Slug, Type: b.Type, Cuisine: b.Cuisine,
		Status: b.Status, Timezone: b.Timezone, Currency: b.Currency, CreatedAt: b.CreatedAt,
	}
}

func toBranchView(b BranchRow) BranchView {
	return BranchView{
		ID: b.ID.String(), BusinessID: b.BusinessID.String(), Name: b.Name,
		Address: b.Address, State: b.State, LGA: b.Lga, IsDefault: b.IsDefault,
		Status: b.Status, CreatedAt: b.CreatedAt,
	}
}

func toAreaView(a AreaRow) AreaView {
	return AreaView{ID: a.ID.String(), BranchID: a.BranchID.String(), Name: a.Name, SortOrder: a.SortOrder}
}

func toDeviceView(d DeviceRow) DeviceView {
	return DeviceView{
		ID: d.ID.String(), BranchID: d.BranchID.String(), Kind: d.Kind, Label: d.Label,
		Locked: d.Locked, LastSeenAt: d.LastSeenAt,
	}
}

func toSettingsView(s SettingsRow) SettingsView {
	raw := json.RawMessage(s.Settings)
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	return SettingsView{BusinessID: s.BusinessID.String(), Settings: raw, UpdatedAt: s.UpdatedAt}
}

// parseID is a small helper for controllers/service.
func parseID(s string) (uuid.UUID, bool) {
	id, err := uuid.Parse(s)
	return id, err == nil
}

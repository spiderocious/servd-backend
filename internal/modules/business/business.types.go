package business

import (
	"encoding/json"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/audit"

	"github.com/google/uuid"
)

// --- row aliases over sqlc-generated rows ---
type (
	BusinessRow   = db.Business
	BranchRow     = db.Branch
	AreaRow       = db.Area
	DeviceRow     = db.Device
	SettingsRow   = db.BusinessSetting
	OnboardingRow = db.Onboarding
)

// --- wire requests ---

type ProfileInput struct {
	Name     string  `json:"name"`
	Type     *string `json:"type"`
	Cuisine  *string `json:"cuisine"` // FLAG-09: restaurant cuisine captured at onboarding
	Timezone string  `json:"timezone"`
	// #6: business-level contact + registration fields shown on the owner Profile tab. All optional —
	// a profile is valid without any. The Profile form submits the whole object, so a field sent as
	// null/absent clears it. These are the BUSINESS's details, distinct from the owner user's own
	// email/phone (on UserView via /me).
	LegalName *string `json:"legalName"`
	Email     *string `json:"email"`
	Phone     *string `json:"phone"`
	CACNumber *string `json:"cacNumber"`
	TaxID     *string `json:"taxId"`
	LogoURL   *string `json:"logoUrl"`
}

// BehaviourPrefs is the cross-module projection of the typed preferences (#30) — just the fields
// other modules act on, resolved to machine-usable values (minutes parsed out of the human strings).
// A pure value object; no JSON tags (it never hits the wire from here — each consuming module shapes
// its own response).
type BehaviourPrefs struct {
	AutoAccept        bool // order placement: auto-accept new orders vs staff "Start preparing"
	PrintTicket       bool // kitchen: print a ticket per order
	TargetPrepMinutes int  // reports Avg-prep-time target (#16); 0 = unset
	LateAfterMinutes  int  // kitchen late-flag threshold; 0 = unset
	FlagLate          bool // kitchen: flag late orders
	ShowPrepTimes     bool // guest menu: show prep times per dish
	ShowSoldOut       bool // guest menu: grey out sold-out dishes vs hide
	TipsEnabled       bool // guest checkout: allow a tip
	DefaultTipPercent int  // suggested tip percent (5/10/15)

	// Tax display (#29) — guest menu reads ShowPricesWithTaxIncluded; receipts read the other two.
	ShowPricesWithTaxIncluded bool
	RoundTaxToNearestNaira    bool
	PrintTaxNumbersOnReceipts bool
}

// DeleteAccountInput is the confirm-to-delete payload (owner gap c). confirmName must echo the
// business's exact name (the danger-zone "type the restaurant name to confirm" step); reason is an
// optional free-text note stored with the deletion.
type DeleteAccountInput struct {
	ConfirmName string `json:"confirmName"`
	Reason      string `json:"reason"`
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
	LegalName *string   `json:"legalName"` // #6
	Email     *string   `json:"email"`     // #6 (business contact, not the owner user's)
	Phone     *string   `json:"phone"`     // #6
	CACNumber *string   `json:"cacNumber"` // #6
	TaxID     *string   `json:"taxId"`     // #6
	LogoURL   *string   `json:"logoUrl"`   // #6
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

// --- audit log (#14) ---

// AuditQuery is the owner audit-log filter (businessId is NOT here — it's forced from the token).
type AuditQuery struct {
	Action string    // exact action match; "" = any
	Since  time.Time // lower time bound; zero = any
	Limit  int64     // clamped ≤500 by the audit lib; 0 ⇒ default 200
}

// AuditView is one audit row for the owner screen: who (actor), what (action), details, where, when.
// Matches the Figma columns Time / Person / Action / Details / Where. No businessId on the wire — the
// owner only ever sees their own, so it would be noise.
type AuditView struct {
	ID        string         `json:"id"`
	ActorID   string         `json:"actorId"`   // "system" for automated actions
	ActorRole string         `json:"actorRole"`
	Action    string         `json:"action"`
	Details   map[string]any `json:"details,omitempty"`
	Where     string         `json:"where,omitempty"`
	At        time.Time      `json:"at"`
}

func toAuditView(e audit.Event) AuditView {
	return AuditView{
		ID: e.ID, ActorID: e.Actor.UserID, ActorRole: e.Actor.Role,
		Action: e.Action, Details: e.Details, Where: e.Where, At: e.At,
	}
}

// --- onboarding / setup-progress (#28) ---

// OnboardingStep is one setup checklist item. `done` is derived live (logo_url set; menu/tables/staff
// rows exist), never a stored guess — so the card always reflects reality.
type OnboardingStep struct {
	ID   string `json:"id"`   // "logo" | "menu" | "tables" | "staff"
	Done bool   `json:"done"`
}

// OnboardingView is the dashboard setup card's whole state: the steps + derived progress + whether
// the owner has dismissed the card. The backend owns which steps count and the done-ness, so the FE
// stops synthesizing progress from row-counts.
type OnboardingView struct {
	Steps          []OnboardingStep `json:"steps"`
	CompletedCount int              `json:"completedCount"`
	Total          int              `json:"total"`
	Dismissed      bool             `json:"dismissed"`
}

// --- mappers ---

func toBusinessView(b BusinessRow) BusinessView {
	return BusinessView{
		ID: b.ID.String(), Name: b.Name, Slug: b.Slug, Type: b.Type, Cuisine: b.Cuisine,
		Status: b.Status, Timezone: b.Timezone, Currency: b.Currency,
		LegalName: b.LegalName, Email: b.Email, Phone: b.Phone,
		CACNumber: b.CacNumber, TaxID: b.TaxID, LogoURL: b.LogoUrl,
		CreatedAt: b.CreatedAt,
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

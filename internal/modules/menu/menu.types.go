package menu

import (
	"time"

	db "servd/backend/internal/db/gen"

	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// --- row aliases ---
type (
	MenuGroupRow    = db.MenuGroup
	CategoryRow     = db.Category
	ItemRow         = db.Item
	VariationRow    = db.Variation
	SideRow         = db.Side
	AvailabilityRow = db.AvailabilityState
	TableRow        = db.Table
)

// ============================ GUEST READ (RFC §3c, §10) ============================

// GuestMenuView is the whole guest payload for GET /menu/:tableToken — the live menu group with its
// categories (tabs), items (cards), and the availability overlay already applied.
type GuestMenuView struct {
	Business   GuestBusiness   `json:"business"`
	MenuGroup  GuestGroup      `json:"menuGroup"`
	Categories []GuestCategory `json:"categories"`
	Currency   string          `json:"currency"`
	Settings   GuestSettings   `json:"settings"` // #30 preference-driven guest flags
	// RequireGuestName: this table asks guests for their name before an order (note-2 #42).
	RequireGuestName bool `json:"requireGuestName"`
	// Table is the scanned table (label for the header chip). Nil only on previews (no table).
	Table *GuestTable `json:"table,omitempty"`
	// Menus is EVERY menu the guest may see at this table right now: live, assigned to the table (or, with
	// no assignment, the branch's), and inside its schedule. The legacy MenuGroup/Categories above mirror
	// Menus[0] so older clients keep working; new clients render all of Menus (tabs).
	Menus []GuestMenuEntry `json:"menus"`
}

// GuestMenuEntry is one menu in GuestMenuView.Menus.
type GuestMenuEntry struct {
	MenuGroup GuestGroup `json:"menuGroup"`
	// Schedule is the raw schedule JSON ("[]" = always) so the client can say when it's served.
	Schedule   string          `json:"schedule"`
	Categories []GuestCategory `json:"categories"`
}

// GuestSettings are the owner preferences (#30) the guest storefront + checkout must read instead of
// hardcoding: whether to show per-dish prep times, whether sold-out dishes are greyed-out (vs hidden),
// and the tipping config (enabled + suggested percent). The guest app reads these so a flipped owner
// toggle actually changes the guest experience.
type GuestSettings struct {
	ShowPrepTimes     bool `json:"showPrepTimes"`
	ShowSoldOut       bool `json:"showSoldOut"`
	TipsEnabled       bool `json:"tipsEnabled"`
	DefaultTipPercent int  `json:"defaultTipPercent"`
	// #29: when true, the guest menu shows prices with tax already included.
	ShowPricesWithTaxIncluded bool `json:"showPricesWithTaxIncluded"`
}

type GuestBusiness struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// LogoURL is the restaurant's brand mark (the storefront header shows it; absent ⇒ name initials).
	LogoURL *string `json:"logoUrl,omitempty"`
	// Location is the branch's human area, e.g. "Bodija, Ibadan" (LGA + state). Empty when unset.
	Location string `json:"location,omitempty"`
	// Address is the branch's street address ("38 Falomo Road, Apapa, Warri") — the welcome card's
	// "Your current location". Empty when the owner hasn't set one.
	Address string `json:"address,omitempty"`
}

// GuestTable is the table the guest scanned: its label, shown as the "Table 2" chip in the header.
type GuestTable struct {
	Label string `json:"label"`
	// Paused: the restaurant has switched ordering off for this table, so the app can say so up front
	// instead of letting the guest fill a basket that checkout will refuse (QA TB-24).
	Paused bool `json:"paused"`
}

type GuestGroup struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Color *string `json:"color"`
}

type GuestCategory struct {
	ID    string      `json:"id"`
	Name  string      `json:"name"`
	Items []GuestItem `json:"items"`
}

type GuestItem struct {
	ID          string           `json:"id"`
	Name        string           `json:"name"`
	Tag         *string          `json:"tag"`
	Description *string          `json:"description"`
	PhotoURL    *string          `json:"photoUrl"`
	PrepMinutes *int32           `json:"prepMinutes"`
	Popular     bool             `json:"popular"`
	SoldOut     bool             `json:"soldOut"`   // from the availability overlay
	BasePrice   *money.Money     `json:"basePrice"` // nil when the item uses variations
	FromPrice   *money.Money     `json:"fromPrice"` // "from {min}" when variations exist
	Variations  []GuestVariation `json:"variations"`
	Sides       []GuestSide      `json:"sides"`
}

type GuestVariation struct {
	ID      string       `json:"id"`
	Label   string       `json:"label"`
	Price   *money.Money `json:"price"` // nil = not offered in this variation
	SoldOut bool         `json:"soldOut"`
}

type GuestSide struct {
	ID      string      `json:"id"`
	Label   string      `json:"label"`
	Price   money.Money `json:"price"`
	SoldOut bool        `json:"soldOut"`
}

// ============================ OWNER AUTHORING ============================

type GroupInput struct {
	BranchID *string `json:"branchId"` // nil = all branches
	Name     string  `json:"name"`
	Color    *string `json:"color"`
	ZOrder   int32   `json:"zOrder"`
	Live     *bool   `json:"live"`
	Schedule string  `json:"schedule"` // raw JSON array string; defaults to "[]"
}

type CategoryInput struct {
	Name      string `json:"name"`
	Visible   bool   `json:"visible"`
	SortOrder int32  `json:"sortOrder"`
}

type VariationInput struct {
	Label      string `json:"label"`
	PriceMinor *int64 `json:"priceMinor"` // nil = not offered
	SortOrder  int32  `json:"sortOrder"`
}

type SideInput struct {
	Label      string `json:"label"`
	PriceMinor int64  `json:"priceMinor"`
	SortOrder  int32  `json:"sortOrder"`
}

type VariationSetInput struct {
	Name       string           `json:"name"`
	Variations []VariationInput `json:"variations"`
}

type SideSetInput struct {
	Name  string      `json:"name"`
	Sides []SideInput `json:"sides"`
}

// --- variation/side set views (owner authoring, #22) ---

// VariationView is one row of a variation set (a size). Price is nil when the size isn't offered.
type VariationView struct {
	ID    string       `json:"id"`
	Label string       `json:"label"`
	Price *money.Money `json:"price"` // nil = not offered in this variation
}

// VariationSetView is a named set of sizes, shared across items in a menu group, with the id an item
// references via ItemInput.VariationSetID. The owner dish editor composes one here and attaches it.
type VariationSetView struct {
	ID         string          `json:"id"`
	GroupID    string          `json:"groupId"`
	Name       string          `json:"name"`
	Variations []VariationView `json:"variations"`
	CreatedAt  time.Time       `json:"createdAt"`
}

// SideView is one add-on in a side set.
type SideView struct {
	ID    string      `json:"id"`
	Label string      `json:"label"`
	Price money.Money `json:"price"`
}

// SideSetView is a named set of add-ons, shared across items in a menu group, referenced via
// ItemInput.SideSetID.
type SideSetView struct {
	ID        string     `json:"id"`
	GroupID   string     `json:"groupId"`
	Name      string     `json:"name"`
	Sides     []SideView `json:"sides"`
	CreatedAt time.Time  `json:"createdAt"`
}

type ItemInput struct {
	CategoryID     string  `json:"categoryId"`
	Name           string  `json:"name"`
	Tag            *string `json:"tag"`
	Description    *string `json:"description"`
	PhotoURL       *string `json:"photoUrl"`
	PrepMinutes    *int32  `json:"prepMinutes"`
	Popular        bool    `json:"popular"`
	Status         string  `json:"status"` // available | sold_out | hidden
	BasePriceMinor *int64  `json:"basePriceMinor"`
	VariationSetID *string `json:"variationSetId"`
	SideSetID      *string `json:"sideSetId"`
	SortOrder      int32   `json:"sortOrder"`
}

// ============================ OWNER/KITCHEN VIEWS ============================

type GroupView struct {
	ID        string    `json:"id"`
	BranchID  *string   `json:"branchId"`
	Name      string    `json:"name"`
	Color     *string   `json:"color"`
	ZOrder    int32     `json:"zOrder"`
	Live      bool      `json:"live"`
	Schedule  string    `json:"schedule"`
	CreatedAt time.Time `json:"createdAt"`
}

type CategoryView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Visible   bool   `json:"visible"`
	SortOrder int32  `json:"sortOrder"`
}

type ItemView struct {
	ID             string       `json:"id"`
	CategoryID     string       `json:"categoryId"`
	Name           string       `json:"name"`
	Tag            *string      `json:"tag"`
	Description    *string      `json:"description"`
	PhotoURL       *string      `json:"photoUrl"`
	PrepMinutes    *int32       `json:"prepMinutes"`
	Popular        bool         `json:"popular"`
	Status         string       `json:"status"`
	BasePrice      *money.Money `json:"basePrice"`
	VariationSetID *string      `json:"variationSetId"`
	SideSetID      *string      `json:"sideSetId"`
	SortOrder      int32        `json:"sortOrder"`
}

// KitchenBoardItem is one row on the 86-board (RFC §2.3): an item + its current availability.
type KitchenBoardItem struct {
	ItemID string     `json:"itemId"`
	Name   string     `json:"name"`
	State  string     `json:"state"` // available | sold_out | unavailable
	Until  *time.Time `json:"until"`
}

// --- GAP 2: the kitchen items list ---
// The 86-board (KitchenBoardItem) only carries the overlay rows a kitchen user has already toggled,
// so a kitchen screen had no reachable source for dish names or individual size/add-on ids. Kitchen
// ItemView is the full, sold-out-reachable list: every live item for the branch with its name, its
// current availability state, and its sizes (variations) and add-ons (sides) each with their own id
// and state — so the kitchen can see named dishes and 86 an individual size or add-on by real id.
type KitchenItemView struct {
	ItemID     string              `json:"itemId"`
	Name       string              `json:"name"`
	GroupID    string              `json:"groupId"`
	GroupName  string              `json:"groupName"`
	State      string              `json:"state"` // available | sold_out | unavailable
	Until      *time.Time          `json:"until"`
	Variations []KitchenOptionView `json:"variations"` // sizes; [] when none
	Sides      []KitchenOptionView `json:"sides"`      // add-ons; [] when none
}

// KitchenOptionView is a size (variation) or add-on (side) with its own availability toggle.
type KitchenOptionView struct {
	ID    string     `json:"id"`
	Label string     `json:"label"`
	State string     `json:"state"` // available | sold_out | unavailable
	Until *time.Time `json:"until"`
}

type AvailabilityInput struct {
	TargetKind string     `json:"targetKind"` // item | variation | side
	TargetID   string     `json:"targetId"`
	State      string     `json:"state"`    // available | sold_out | unavailable
	Until      *time.Time `json:"until"`    // nil = indefinite
	BranchID   *string    `json:"branchId"` // nil = all branches
}

// --- mappers ---

func toGroupView(g MenuGroupRow) GroupView {
	v := GroupView{
		ID: g.ID.String(), Name: g.Name, Color: g.Color, ZOrder: g.ZOrder,
		Live: g.Live, Schedule: g.Schedule, CreatedAt: g.CreatedAt,
	}
	if g.BranchID.Valid {
		s := uuid.UUID(g.BranchID.Bytes).String()
		v.BranchID = &s
	}
	return v
}

func toCategoryView(c CategoryRow) CategoryView {
	return CategoryView{ID: c.ID.String(), Name: c.Name, Visible: c.Visible, SortOrder: c.SortOrder}
}

func toItemView(i ItemRow, cur money.Currency) ItemView {
	v := ItemView{
		ID: i.ID.String(), CategoryID: i.CategoryID.String(), Name: i.Name, Tag: i.Tag,
		Description: i.Description, PhotoURL: i.PhotoUrl, PrepMinutes: i.PrepMinutes,
		Popular: i.Popular, Status: i.Status, SortOrder: i.SortOrder,
	}
	if i.BasePriceMinor != nil {
		m := money.New(*i.BasePriceMinor, cur)
		v.BasePrice = &m
	}
	if i.VariationSetID.Valid {
		s := uuid.UUID(i.VariationSetID.Bytes).String()
		v.VariationSetID = &s
	}
	if i.SideSetID.Valid {
		s := uuid.UUID(i.SideSetID.Bytes).String()
		v.SideSetID = &s
	}
	return v
}

func toVariationView(v VariationRow, cur money.Currency) VariationView {
	out := VariationView{ID: v.ID.String(), Label: v.Label}
	if v.PriceMinor != nil {
		m := money.New(*v.PriceMinor, cur)
		out.Price = &m
	}
	return out
}

func toVariationSetView(set db.VariationSet, rows []VariationRow, cur money.Currency) VariationSetView {
	vs := VariationSetView{
		ID: set.ID.String(), GroupID: set.MenuGroupID.String(), Name: set.Name,
		Variations: make([]VariationView, 0, len(rows)), CreatedAt: set.CreatedAt,
	}
	for _, v := range rows {
		vs.Variations = append(vs.Variations, toVariationView(v, cur))
	}
	return vs
}

func toSideView(s SideRow, cur money.Currency) SideView {
	return SideView{ID: s.ID.String(), Label: s.Label, Price: money.New(s.PriceMinor, cur)}
}

func toSideSetView(set db.SideSet, rows []SideRow, cur money.Currency) SideSetView {
	ss := SideSetView{
		ID: set.ID.String(), GroupID: set.MenuGroupID.String(), Name: set.Name,
		Sides: make([]SideView, 0, len(rows)), CreatedAt: set.CreatedAt,
	}
	for _, s := range rows {
		ss.Sides = append(ss.Sides, toSideView(s, cur))
	}
	return ss
}

func parseID(s string) (uuid.UUID, bool) {
	id, err := uuid.Parse(s)
	return id, err == nil
}

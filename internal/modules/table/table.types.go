package table

import (
	"encoding/json"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
)

// Table status (RFC §3 domain, ui-detail §4.5). paused = guests can only call a waiter, not order.
const (
	StatusActive   = "active"
	StatusPaused   = "paused"
	StatusInactive = "inactive"

	uaIOS     = "ios"
	uaAndroid = "android"
	uaOther   = "other"
)

// TableListFilter is the owner tables-list filter (note-2 #30): optional status + area. A nil field
// means "no filter on that dimension", so the unfiltered list and a filtered list share one path.
type TableListFilter struct {
	Status *string    // nil ⇒ any status; otherwise one of the Status* constants
	AreaID *uuid.UUID // nil ⇒ any area
	Search *string    // nil ⇒ none; matches the label or the area name (case-insensitive)
}

// TablePageView is one numbered page of the owner tables list (GET /owner/tables?page=&pageSize=).
type TablePageView struct {
	Tables   []TableView `json:"tables"`
	Total    int64       `json:"total"`
	Page     int32       `json:"page"`
	PageSize int32       `json:"pageSize"`
}

// Bulk actions (POST /owner/table-bulk).
const (
	BulkPause      = "pause"
	BulkResume     = "resume"
	BulkDelete     = "delete"
	BulkMoveArea   = "move-area"
	BulkMenuGroups = "menu-groups"
)

// BulkMaxTables caps one bulk request.
const BulkMaxTables = 500

// BulkFilters is the filter set an "all matching" selection carries; re-evaluated at execution time.
type BulkFilters struct {
	Status string `json:"status"`
	Area   string `json:"area"`
	Q      string `json:"q"`
}

// BulkPayload is the action's argument. AreaID "" / null on move-area clears the area.
type BulkPayload struct {
	AreaID       *string  `json:"areaId"`
	MenuGroupIDs []string `json:"menuGroupIds"`
}

// BulkReq is one bulk request: either explicit `ids`, or `all:true` + `filters` (all tables matching).
type BulkReq struct {
	Action  string      `json:"action"`
	IDs     []string    `json:"ids"`
	All     bool        `json:"all"`
	Filters BulkFilters `json:"filters"`
	Payload BulkPayload `json:"payload"`
}

// BulkItem is the outcome for one table.
type BulkItem struct {
	TableID string `json:"tableId"`
	OK      bool   `json:"ok"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// BulkResult is the whole batch's outcome. Failed tables are listed so the UI keeps them selected.
type BulkResult struct {
	Action    string     `json:"action"`
	Total     int        `json:"total"`
	Succeeded int        `json:"succeeded"`
	Failed    int        `json:"failed"`
	Results   []BulkItem `json:"results"`
}

// QRStyle is how a table's QR is rendered for guests (note-2 #42): the colour of the code, whether the
// Servd logo sits in the centre, the printed frame, the label printed under the code and the
// call-to-action printed above it. Stored as JSON on the table; DefaultQRStyle fills anything unset.
type QRStyle struct {
	Colour string `json:"colour"` // #RRGGBB
	Logo   bool   `json:"logo"`
	Frame  string `json:"frame"` // none | card | tent | sticker
	Label  string `json:"label"` // printed under the code; "" ⇒ the table's own name
	CTA    string `json:"cta"`   // printed above the code
}

// QR frame options.
const (
	FrameNone    = "none"
	FrameCard    = "card"
	FrameTent    = "tent"
	FrameSticker = "sticker"
)

const (
	defaultQRColour = "#1E3A8A"
	defaultQRCTA    = "Scan to order & pay"
)

// DefaultQRStyle is what a table looks like until the owner styles it.
func DefaultQRStyle() QRStyle {
	return QRStyle{Colour: defaultQRColour, Logo: true, Frame: FrameCard, Label: "", CTA: defaultQRCTA}
}

// parseQRStyle reads the stored JSON over the defaults, so a '{}' (or older, partial) value still
// yields a complete style. A corrupt value falls back to the defaults rather than failing the read.
func parseQRStyle(raw string) QRStyle {
	st := DefaultQRStyle()
	if strings.TrimSpace(raw) == "" || raw == "{}" {
		return st
	}
	var stored struct {
		Colour *string `json:"colour"`
		Logo   *bool   `json:"logo"`
		Frame  *string `json:"frame"`
		Label  *string `json:"label"`
		CTA    *string `json:"cta"`
	}
	if json.Unmarshal([]byte(raw), &stored) != nil {
		return st
	}
	if stored.Colour != nil {
		st.Colour = *stored.Colour
	}
	if stored.Logo != nil {
		st.Logo = *stored.Logo
	}
	if stored.Frame != nil {
		st.Frame = *stored.Frame
	}
	if stored.Label != nil {
		st.Label = *stored.Label
	}
	if stored.CTA != nil && *stored.CTA != "" {
		st.CTA = *stored.CTA
	}
	return st
}

// --- wire requests ---

// CreateTableReq creates a table in a branch (optionally an area), minting its QR token.
type CreateTableReq struct {
	BranchID string  `json:"branchId"`
	AreaID   *string `json:"areaId"`
	Label    string  `json:"label"`
	Seats    int32   `json:"seats"`
	Tag      *string `json:"tag"`  // FLAG-12: optional short code, e.g. "T1"
	Note     *string `json:"note"` // FLAG-12: optional free-text, e.g. "Window seat"
	// note-2 #42 (all optional): the readable table link, the QR styling and the guest-name gate.
	Slug             *string  `json:"slug"`
	QRStyle          *QRStyle `json:"qrStyle"`
	RequireGuestName *bool    `json:"requireGuestName"`
	// PayTiming (sprint 019 S1): "before" | "after". nil ⇒ default "after" on create.
	PayTiming *string `json:"payTiming"`
}

// UpdateTableReq edits a table's label/seats/area. tag/note (FLAG-12): nil = leave unchanged,
// "" = clear.
type UpdateTableReq struct {
	Label  string  `json:"label"`
	Seats  int32   `json:"seats"`
	AreaID *string `json:"areaId"`
	Tag    *string `json:"tag"`
	Note   *string `json:"note"`
	// note-2 #42. nil ⇒ unchanged. Slug "" ⇒ clear it (the table falls back to its random QR code).
	// QRStyle replaces the whole style when present.
	Slug             *string  `json:"slug"`
	QRStyle          *QRStyle `json:"qrStyle"`
	RequireGuestName *bool    `json:"requireGuestName"`
	// PayTiming (sprint 019 S1): nil ⇒ unchanged; "before" | "after".
	PayTiming *string `json:"payTiming"`
}

// SetMenuGroupsReq replaces the set of menu groups a table shows.
type SetMenuGroupsReq struct {
	MenuGroupIDs []string `json:"menuGroupIds"`
}

// --- wire responses ---

type TableView struct {
	ID        string  `json:"id"`
	BranchID  string  `json:"branchId"`
	AreaID    *string `json:"areaId"`
	Label     string  `json:"label"`
	Tag       *string `json:"tag"`  // FLAG-12
	Note      *string `json:"note"` // FLAG-12
	Seats     int32   `json:"seats"`
	Status    string  `json:"status"`
	CreatedAt string  `json:"createdAt"`
	// QRURL is the guest short link printed on the table's QR (`<guestBase>/m/<slug-or-code>`); null only if
	// the table has no active QR code yet. The owner list shows it in its "QR code" column.
	QRURL *string `json:"qrUrl"`
	// ScansToday is filled on the paged owner list (scans since local midnight, Lagos); nil elsewhere.
	ScansToday *int64 `json:"scansToday,omitempty"`
	// note-2 #42.
	Slug             *string `json:"slug"`
	QRStyle          QRStyle `json:"qrStyle"`
	RequireGuestName bool    `json:"requireGuestName"`
	PayTiming        string  `json:"payTiming"`
	// MenuGroupIDs is populated only on the single-table GET (FLAG-13), so the owner's "change menu
	// groups" editor can pre-fill the current selection. Omitted (nil) on the list view to avoid an
	// N+1; present and possibly empty ([]) on GET /owner/tables/:id.
	MenuGroupIDs []string `json:"menuGroupIds,omitempty"`
	// Occupancy is the table's live session (seated/opened) when it currently has an open one, else
	// null. Populated on the owner list (GET /owner/tables) so the UI can hide "open for walk-in" on
	// an already-open table; null everywhere it isn't computed. Distinct from Status, which is the
	// table's config state (active/paused), not whether guests are seated right now.
	Occupancy *TableOccupancyView `json:"occupancy"`
}

// TableOccupancyView is a table's current open session, shown on the owner list.
type TableOccupancyView struct {
	SessionID   string `json:"sessionId"`
	SeatedCount *int32 `json:"seatedCount"`
	OpenedAt    string `json:"openedAt"` // ISO
}

// QRView is the QR short-link + the raw token (the client renders the QR image from the link).
type QRView struct {
	TableID string `json:"tableId"`
	Label   string `json:"label"`
	Token   string `json:"token"`
	// Slug is the table's custom short-link code when it has one; URL then uses it instead of Token.
	Slug *string `json:"slug"`
	URL  string  `json:"url"` // <guestBase>/m/<slug-or-code>
}

// SlugCheckView is the availability answer for a candidate table link.
type SlugCheckView struct {
	Slug      string `json:"slug"` // the normalised candidate
	Available bool   `json:"available"`
	// Reason is "" when available; otherwise "invalid" (bad shape), "reserved" or "taken".
	Reason string `json:"reason,omitempty"`
}

// ScanCountView is "scans today" for a table (or the whole business).
type ScanCountView struct {
	TableID string `json:"tableId,omitempty"`
	Since   string `json:"since"`
	Count   int64  `json:"count"`
}

// --- mappers ---

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func toTableView(t db.Table) TableView {
	v := TableView{
		ID: t.ID.String(), BranchID: t.BranchID.String(), Label: t.Label, Tag: t.Tag, Note: t.Note,
		Seats: t.Seats, Status: t.Status, CreatedAt: iso(t.CreatedAt),
		Slug: t.Slug, QRStyle: parseQRStyle(t.QrStyle), RequireGuestName: t.RequireGuestName, PayTiming: t.PayTiming,
	}
	if t.AreaID.Valid {
		s := uuid.UUID(t.AreaID.Bytes).String()
		v.AreaID = &s
	}
	return v
}

// uaClass coarsely classifies a user-agent for scan analytics without storing PII.
func uaClass(ua string) string {
	switch {
	case strings.Contains(ua, "iPhone") || strings.Contains(ua, "iPad") || strings.Contains(ua, "iOS"):
		return uaIOS
	case strings.Contains(ua, "Android"):
		return uaAndroid
	default:
		return uaOther
	}
}

package table

import (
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
}

// UpdateTableReq edits a table's label/seats/area. tag/note (FLAG-12): nil = leave unchanged,
// "" = clear.
type UpdateTableReq struct {
	Label  string  `json:"label"`
	Seats  int32   `json:"seats"`
	AreaID *string `json:"areaId"`
	Tag    *string `json:"tag"`
	Note   *string `json:"note"`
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
	URL     string `json:"url"` // <guestBase>/m/<code>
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

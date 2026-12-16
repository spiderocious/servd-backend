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

// --- wire requests ---

// CreateTableReq creates a table in a branch (optionally an area), minting its QR token.
type CreateTableReq struct {
	BranchID string  `json:"branchId"`
	AreaID   *string `json:"areaId"`
	Label    string  `json:"label"`
	Seats    int32   `json:"seats"`
}

// UpdateTableReq edits a table's label/seats/area.
type UpdateTableReq struct {
	Label  string  `json:"label"`
	Seats  int32   `json:"seats"`
	AreaID *string `json:"areaId"`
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
	Seats     int32   `json:"seats"`
	Status    string  `json:"status"`
	CreatedAt string  `json:"createdAt"`
}

// QRView is the QR short-link + the raw token (the client renders the QR image from the link).
type QRView struct {
	TableID string `json:"tableId"`
	Label   string `json:"label"`
	Token   string `json:"token"`
	URL     string `json:"url"` // <guestBase>/t/<token>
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
		ID: t.ID.String(), BranchID: t.BranchID.String(), Label: t.Label, Seats: t.Seats,
		Status: t.Status, CreatedAt: iso(t.CreatedAt),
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

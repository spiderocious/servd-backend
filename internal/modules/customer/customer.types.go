package customer

import (
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// --- wire types (owner Customers section) ---

// CustomerRow is one line in the Customers list: a phone-grouped guest with their roll-up stats.
type CustomerRow struct {
	Phone      string      `json:"phone"`
	Name       string      `json:"name"` // "" when the guest never gave a name (UI renders "—")
	Visits     int64       `json:"visits"`
	TotalSpent money.Money `json:"totalSpent"`
	Status     string      `json:"status"` // "new" | "returning"
	FirstVisit time.Time   `json:"firstVisit"`
	LastOrder  time.Time   `json:"lastOrder"`
}

// CustomerList is the paged list payload ("Showing len(customers) of total").
type CustomerList struct {
	Customers []CustomerRow `json:"customers"`
	Total     int64         `json:"total"`
	Page      int           `json:"page"`
	PageSize  int           `json:"pageSize"`
}

// CustomerHeader is the detail-page header (name, phone, first visit, status) + the 4 stat tiles.
type CustomerHeader struct {
	Phone           string      `json:"phone"`
	Name            string      `json:"name"`
	Status          string      `json:"status"`
	FirstVisit      time.Time   `json:"firstVisit"`
	FirstVisitTable string      `json:"firstVisitTable"` // table label of the earliest order; "" if takeaway
	Visits          int64       `json:"visits"`
	UsualCount      int64       `json:"usualCount"` // distinct dishes (Usually-orders tab count)
	NotesCount      int64       `json:"notesCount"` // orders with a kitchen note (Notes tab count)
	TotalSpent      money.Money `json:"totalSpent"`
	AverageOrder    money.Money `json:"averageOrder"`
	LastOrder       time.Time   `json:"lastOrder"`
}

// CustomerOrderRow is a row in the detail "Order history" tab.
type CustomerOrderRow struct {
	ID           string      `json:"id"`
	Ref          string      `json:"ref"`
	PlacedAt     time.Time   `json:"placedAt"`
	TableLabel   string      `json:"tableLabel"` // "" = takeaway
	Items        int64       `json:"items"`
	PaymentState string      `json:"paymentState"`
	Total        money.Money `json:"total"`
}

// CustomerOrders is the paged order-history payload. `tables` is the set of tables this customer has
// used (for the order-filter "Table" dropdown); it does not change with the active filter.
type CustomerOrders struct {
	Orders   []CustomerOrderRow `json:"orders"`
	Total    int64              `json:"total"`
	Page     int                `json:"page"`
	PageSize int                `json:"pageSize"`
	Tables   []TableOption      `json:"tables"`
}

// OrderFilter is the optional order-history filter set (the "Filter orders" sheet). A zero value means
// no filter. Dates are inclusive; TableID/PaymentState are matched exactly when set.
type OrderFilter struct {
	Search       string
	Since        *time.Time
	Until        *time.Time
	TableID      *uuid.UUID
	PaymentState string
}

// TableOption is one entry in the order-filter "Table" dropdown (the tables this customer has used).
type TableOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// UsualItemRow is a dish in the "Usually orders" tab.
type UsualItemRow struct {
	Dish         string      `json:"dish"`
	TimesOrdered int64       `json:"timesOrdered"`
	UsualChoice  string      `json:"usualChoice"` // the dish's most-frequent variation/modifier; "" if none
	Spent        money.Money `json:"spent"`
	LastOrdered  time.Time   `json:"lastOrdered"`
	TopPick      bool        `json:"topPick"` // true for the single most-ordered dish
}

// UsualSummary is the three cards under the usual-items table.
type UsualSummary struct {
	UsualTable       string `json:"usualTable"` // "" when every visit was takeaway
	UsualTableVisits int64  `json:"usualTableVisits"`
	TakeawayVisits   int64  `json:"takeawayVisits"`
}

// CustomerUsual is the whole "Usually orders" tab.
type CustomerUsual struct {
	Items   []UsualItemRow `json:"items"`
	Summary UsualSummary   `json:"summary"`
}

// NoteRow is one aggregated "Note for kitchen" the guest left.
type NoteRow struct {
	Ref        string    `json:"ref"`
	PlacedAt   time.Time `json:"placedAt"`
	TableLabel string    `json:"tableLabel"`
	Note       string    `json:"note"`
}

// StaffNoteRow is one entry in the "Staff notes" thread on the customer sidebar — a note a staff
// member wrote about this guest (distinct from the guest-left kitchen notes).
type StaffNoteRow struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"` // staff display name ("" if the author was removed)
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
}

// --- mappers (row → wire) ---

const statusReturningThreshold = 1 // > 1 visit = returning, else new

func statusFor(visits int64) string {
	if visits > statusReturningThreshold {
		return "returning"
	}
	return "new"
}

func listRowToWire(r db.ListCustomersRow, cur money.Currency) CustomerRow {
	return CustomerRow{
		Phone:      r.Phone,
		Name:       r.Name,
		Visits:     r.Visits,
		TotalSpent: money.New(r.TotalSpentMinor, cur),
		Status:     statusFor(r.Visits),
		FirstVisit: r.FirstVisit,
		LastOrder:  r.LastOrder,
	}
}

func headerToWire(r db.GetCustomerHeaderRow, cur money.Currency) CustomerHeader {
	avg := int64(0)
	if r.Visits > 0 {
		avg = r.TotalSpentMinor / r.Visits
	}
	return CustomerHeader{
		Phone:           r.Phone,
		Name:            r.Name,
		Status:          statusFor(r.Visits),
		FirstVisit:      r.FirstVisit,
		FirstVisitTable: derefStr(r.FirstVisitTable),
		Visits:          r.Visits,
		UsualCount:      r.UsualCount,
		NotesCount:      r.NotesCount,
		TotalSpent:      money.New(r.TotalSpentMinor, cur),
		AverageOrder:    money.New(avg, cur),
		LastOrder:       r.LastOrder,
	}
}

func orderRowToWire(r db.ListCustomerOrdersRow, cur money.Currency) CustomerOrderRow {
	return CustomerOrderRow{
		ID:           r.ID.String(),
		Ref:          r.Ref,
		PlacedAt:     r.PlacedAt,
		TableLabel:   derefStr(r.TableLabel),
		Items:        r.Items,
		PaymentState: r.PaymentState,
		Total:        money.New(r.TotalMinor, cur),
	}
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

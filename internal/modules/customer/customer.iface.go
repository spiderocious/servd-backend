package customer

import (
	"context"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
)

// Repository is the datastore seam for the Customers section. All reads are business-scoped; phone is
// the grouping key. Pure data access, no business logic.
type Repository interface {
	ListCustomers(ctx context.Context, businessID uuid.UUID, search string, limit, offset int32) ([]db.ListCustomersRow, error)
	CountCustomers(ctx context.Context, businessID uuid.UUID, search string) (int64, error)
	GetHeader(ctx context.Context, businessID uuid.UUID, phone string) (db.GetCustomerHeaderRow, bool, error)
	ListOrders(ctx context.Context, businessID uuid.UUID, phone string, f OrderFilter, limit, offset int32) ([]db.ListCustomerOrdersRow, error)
	CountOrders(ctx context.Context, businessID uuid.UUID, phone string, f OrderFilter) (int64, error)
	ListOrderTables(ctx context.Context, businessID uuid.UUID, phone string) ([]db.ListCustomerOrderTablesRow, error)
	ListUsualItems(ctx context.Context, businessID uuid.UUID, phone string, limit int32) ([]db.ListCustomerUsualItemsRow, error)
	UsualTable(ctx context.Context, businessID uuid.UUID, phone string) (db.CustomerUsualTableRow, error)
	ListNotes(ctx context.Context, businessID uuid.UUID, phone string, limit int32) ([]db.ListCustomerNotesRow, error)
	DeletePII(ctx context.Context, businessID uuid.UUID, phone string) (int64, error)
	ListStaffNotes(ctx context.Context, businessID uuid.UUID, phone string, limit int32) ([]db.ListCustomerStaffNotesRow, error)
	CreateStaffNote(ctx context.Context, businessID, authorID uuid.UUID, phone, body string) (db.CreateCustomerStaffNoteRow, error)
	authorNameFor(ctx context.Context, authorID uuid.UUID) (string, error)
	DeleteStaffNotes(ctx context.Context, businessID uuid.UUID, phone string) (int64, error)
}

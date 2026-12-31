package customer

import (
	"context"
	"strings"
	"testing"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
)

// fakeRepo is an in-memory Repository for the staff-notes service tests. Only the methods the tests
// exercise carry behaviour; the rest return zero values (the Customers reads are covered by integration).
type fakeRepo struct {
	notes       []db.ListCustomerStaffNotesRow
	created     []db.CreateCustomerStaffNoteParams
	authorNames map[uuid.UUID]string
	piiRows     int64
	deletedPh   []string // phones whose staff notes were deleted
}

func (f *fakeRepo) ListCustomers(context.Context, uuid.UUID, string, int32, int32) ([]db.ListCustomersRow, error) {
	return nil, nil
}
func (f *fakeRepo) CountCustomers(context.Context, uuid.UUID, string) (int64, error) { return 0, nil }
func (f *fakeRepo) GetHeader(context.Context, uuid.UUID, string) (db.GetCustomerHeaderRow, bool, error) {
	return db.GetCustomerHeaderRow{}, false, nil
}
func (f *fakeRepo) ListOrders(context.Context, uuid.UUID, string, OrderFilter, int32, int32) ([]db.ListCustomerOrdersRow, error) {
	return nil, nil
}
func (f *fakeRepo) CountOrders(context.Context, uuid.UUID, string, OrderFilter) (int64, error) {
	return 0, nil
}
func (f *fakeRepo) ListOrderTables(context.Context, uuid.UUID, string) ([]db.ListCustomerOrderTablesRow, error) {
	return nil, nil
}
func (f *fakeRepo) ListUsualItems(context.Context, uuid.UUID, string, int32) ([]db.ListCustomerUsualItemsRow, error) {
	return nil, nil
}
func (f *fakeRepo) UsualTable(context.Context, uuid.UUID, string) (db.CustomerUsualTableRow, error) {
	return db.CustomerUsualTableRow{}, nil
}
func (f *fakeRepo) ListNotes(context.Context, uuid.UUID, string, int32) ([]db.ListCustomerNotesRow, error) {
	return nil, nil
}
func (f *fakeRepo) DeletePII(context.Context, uuid.UUID, string) (int64, error) {
	return f.piiRows, nil
}
func (f *fakeRepo) ListStaffNotes(context.Context, uuid.UUID, string, int32) ([]db.ListCustomerStaffNotesRow, error) {
	return f.notes, nil
}
func (f *fakeRepo) CreateStaffNote(_ context.Context, businessID, authorID uuid.UUID, phone, body string) (db.CreateCustomerStaffNoteRow, error) {
	f.created = append(f.created, db.CreateCustomerStaffNoteParams{
		BusinessID: businessID, Phone: phone, AuthorUserID: authorID, Body: body,
	})
	return db.CreateCustomerStaffNoteRow{ID: uuid.New(), Body: body}, nil
}
func (f *fakeRepo) authorNameFor(_ context.Context, authorID uuid.UUID) (string, error) {
	return f.authorNames[authorID], nil
}
func (f *fakeRepo) DeleteStaffNotes(_ context.Context, _ uuid.UUID, phone string) (int64, error) {
	f.deletedPh = append(f.deletedPh, phone)
	return 0, nil
}

func newService(r Repository) *service { return NewService(r) }

func TestAddStaffNote_RejectsEmpty(t *testing.T) {
	svc := newService(&fakeRepo{})
	res := svc.AddStaffNote(context.Background(), uuid.New(), uuid.New(), "08000000001", "   ")
	if res.IsOk() {
		t.Fatal("expected empty note to fail")
	}
	if got := res.Failure().Code.Identity; got != CodeNoteEmpty.Identity {
		t.Fatalf("code = %s, want %s", got, CodeNoteEmpty.Identity)
	}
}

func TestAddStaffNote_RejectsTooLong(t *testing.T) {
	svc := newService(&fakeRepo{})
	res := svc.AddStaffNote(context.Background(), uuid.New(), uuid.New(), "08000000001", strings.Repeat("x", maxNoteLen+1))
	if res.IsOk() {
		t.Fatal("expected over-long note to fail")
	}
	if got := res.Failure().Code.Identity; got != CodeNoteTooLong.Identity {
		t.Fatalf("code = %s, want %s", got, CodeNoteTooLong.Identity)
	}
}

func TestAddStaffNote_PersistsAndResolvesAuthor(t *testing.T) {
	author := uuid.New()
	repo := &fakeRepo{authorNames: map[uuid.UUID]string{author: "Tolu A."}}
	svc := newService(repo)

	res := svc.AddStaffNote(context.Background(), uuid.New(), author, "08000000001", "  Likes Table 4.  ")
	if !res.IsOk() {
		t.Fatalf("unexpected failure: %v", res.Failure())
	}
	if len(repo.created) != 1 {
		t.Fatalf("created %d notes, want 1", len(repo.created))
	}
	if repo.created[0].Body != "Likes Table 4." {
		t.Fatalf("body = %q, want trimmed %q", repo.created[0].Body, "Likes Table 4.")
	}
	if got := res.Value().Author; got != "Tolu A." {
		t.Fatalf("author = %q, want %q", got, "Tolu A.")
	}
	if res.SuccessCode().Identity != CodeNoteCreated.Identity {
		t.Fatalf("success code = %s, want %s", res.SuccessCode().Identity, CodeNoteCreated.Identity)
	}
}

func TestDelete_AlsoRemovesStaffNotes(t *testing.T) {
	repo := &fakeRepo{piiRows: 3}
	svc := newService(repo)

	res := svc.Delete(context.Background(), uuid.New(), "08000000001")
	if !res.IsOk() {
		t.Fatalf("unexpected failure: %v", res.Failure())
	}
	if len(repo.deletedPh) != 1 || repo.deletedPh[0] != "08000000001" {
		t.Fatalf("staff notes not deleted for the phone: %v", repo.deletedPh)
	}
}

func TestDelete_NotFoundWhenNoRows(t *testing.T) {
	repo := &fakeRepo{piiRows: 0}
	svc := newService(repo)

	res := svc.Delete(context.Background(), uuid.New(), "08000000009")
	if res.IsOk() {
		t.Fatal("expected not-found when no PII rows matched")
	}
	if res.Failure().Code.Identity != CodeNotFound.Identity {
		t.Fatalf("code = %s, want %s", res.Failure().Code.Identity, CodeNotFound.Identity)
	}
	if len(repo.deletedPh) != 0 {
		t.Fatal("should not delete staff notes when the customer was not found")
	}
}

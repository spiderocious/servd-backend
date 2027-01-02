package customer

import (
	"context"
	"strings"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// service holds the Customers section business logic: it owns paging math, the New/Returning rule,
// the "top pick" flag and money wrapping. No gin, no HTTP. Currency is NGN today (money is a value
// object, so a multi-currency future is a data change, not a rewrite here).
type service struct {
	repo Repository
	cur  money.Currency
}

// NewService builds the service. Currency is the platform currency (NGN today).
func NewService(repo Repository) *service { return &service{repo: repo, cur: money.NGN} }

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

const (
	defaultPageSize = 25
	maxPageSize     = 100
	usualItemsLimit = 20   // dishes shown in "Usually orders"
	notesLimit      = 50   // kitchen notes shown in the Notes tab
	staffNotesLimit = 50   // staff notes shown in the sidebar thread
	maxNoteLen      = 1000 // max characters in a staff note
)

func clampPage(page, pageSize int) (int, int, int32, int32) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}
	if pageSize > maxPageSize {
		pageSize = maxPageSize
	}
	offset := (page - 1) * pageSize
	return page, pageSize, int32(pageSize), int32(offset)
}

// List returns one page of phone-grouped customers for a business, with optional name/phone search.
func (s *service) List(ctx context.Context, businessID uuid.UUID, search string, page, pageSize int) httpx.ServiceResult[CustomerList] {
	page, pageSize, lim, off := clampPage(page, pageSize)
	search = escapeLike(strings.TrimSpace(search))

	rows, err := s.repo.ListCustomers(ctx, businessID, search, lim, off)
	if err != nil {
		return persist[CustomerList]("list customers", err)
	}
	total, err := s.repo.CountCustomers(ctx, businessID, search)
	if err != nil {
		return persist[CustomerList]("count customers", err)
	}

	out := make([]CustomerRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, listRowToWire(r, s.cur))
	}
	return httpx.Ok(CustomerList{Customers: out, Total: total, Page: page, PageSize: pageSize}, CodeList)
}

// Detail returns the header + stat tiles for one customer (by phone).
func (s *service) Detail(ctx context.Context, businessID uuid.UUID, phone string) httpx.ServiceResult[CustomerHeader] {
	phone = strings.TrimSpace(phone)
	row, ok, err := s.repo.GetHeader(ctx, businessID, phone)
	if err != nil {
		return persist[CustomerHeader]("customer header", err)
	}
	if !ok {
		return fail[CustomerHeader](CodeNotFound)
	}
	return httpx.Ok(headerToWire(row, s.cur), CodeDetail)
}

// Orders returns one page of a customer's order history, under the given filter, plus the set of tables
// the customer has used (for the filter dropdown).
func (s *service) Orders(ctx context.Context, businessID uuid.UUID, phone string, f OrderFilter, page, pageSize int) httpx.ServiceResult[CustomerOrders] {
	phone = strings.TrimSpace(phone)
	f.Search = escapeLike(strings.TrimSpace(f.Search))
	page, pageSize, lim, off := clampPage(page, pageSize)

	rows, err := s.repo.ListOrders(ctx, businessID, phone, f, lim, off)
	if err != nil {
		return persist[CustomerOrders]("customer orders", err)
	}
	total, err := s.repo.CountOrders(ctx, businessID, phone, f)
	if err != nil {
		return persist[CustomerOrders]("count customer orders", err)
	}
	tableRows, err := s.repo.ListOrderTables(ctx, businessID, phone)
	if err != nil {
		return persist[CustomerOrders]("customer order tables", err)
	}

	out := make([]CustomerOrderRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, orderRowToWire(r, s.cur))
	}
	tables := make([]TableOption, 0, len(tableRows))
	for _, t := range tableRows {
		tables = append(tables, TableOption{ID: uuid.UUID(t.TableID.Bytes).String(), Label: t.Label})
	}
	return httpx.Ok(CustomerOrders{Orders: out, Total: total, Page: page, PageSize: pageSize, Tables: tables}, CodeOrders)
}

// Usual returns the "Usually orders" tab: per-dish rollup (top pick flagged) + the summary cards.
func (s *service) Usual(ctx context.Context, businessID uuid.UUID, phone string) httpx.ServiceResult[CustomerUsual] {
	phone = strings.TrimSpace(phone)
	rows, err := s.repo.ListUsualItems(ctx, businessID, phone, usualItemsLimit)
	if err != nil {
		return persist[CustomerUsual]("customer usual items", err)
	}
	summaryRow, err := s.repo.UsualTable(ctx, businessID, phone)
	if err != nil {
		return persist[CustomerUsual]("customer usual table", err)
	}

	items := make([]UsualItemRow, 0, len(rows))
	for i, r := range rows {
		items = append(items, UsualItemRow{
			Dish:         r.Dish,
			TimesOrdered: r.TimesOrdered,
			UsualChoice:  derefStr(r.UsualChoice),
			Spent:        money.New(r.SpentMinor, s.cur),
			LastOrdered:  r.LastOrdered,
			TopPick:      i == 0, // rows come ordered by times_ordered DESC; the first is the top pick
		})
	}
	return httpx.Ok(CustomerUsual{
		Items: items,
		Summary: UsualSummary{
			UsualTable:       summaryRow.UsualTable,
			UsualTableVisits: summaryRow.UsualTableVisits,
			TakeawayVisits:   summaryRow.TakeawayVisits,
		},
	}, CodeUsual)
}

// Notes returns the guest's aggregated "Note for kitchen" entries.
func (s *service) Notes(ctx context.Context, businessID uuid.UUID, phone string) httpx.ServiceResult[[]NoteRow] {
	phone = strings.TrimSpace(phone)
	rows, err := s.repo.ListNotes(ctx, businessID, phone, notesLimit)
	if err != nil {
		return persist[[]NoteRow]("customer notes", err)
	}
	out := make([]NoteRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, NoteRow{
			Ref:        r.Ref,
			PlacedAt:   r.PlacedAt,
			TableLabel: derefStr(r.TableLabel),
			Note:       derefStr(r.Note),
		})
	}
	return httpx.Ok(out, CodeNotes)
}

// StaffNotes returns the team "Staff notes" thread for a customer (newest first).
func (s *service) StaffNotes(ctx context.Context, businessID uuid.UUID, phone string) httpx.ServiceResult[[]StaffNoteRow] {
	phone = strings.TrimSpace(phone)
	rows, err := s.repo.ListStaffNotes(ctx, businessID, phone, staffNotesLimit)
	if err != nil {
		return persist[[]StaffNoteRow]("customer staff notes", err)
	}
	out := make([]StaffNoteRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, StaffNoteRow{
			ID:        r.ID.String(),
			Author:    r.AuthorName,
			Body:      r.Body,
			CreatedAt: r.CreatedAt,
		})
	}
	return httpx.Ok(out, CodeStaffNotes)
}

// AddStaffNote appends a note (authored by the signed-in staff member) to a customer's thread.
func (s *service) AddStaffNote(ctx context.Context, businessID, authorID uuid.UUID, phone, body string) httpx.ServiceResult[StaffNoteRow] {
	phone = strings.TrimSpace(phone)
	body = strings.TrimSpace(body)
	if body == "" {
		return fail[StaffNoteRow](CodeNoteEmpty)
	}
	if len([]rune(body)) > maxNoteLen {
		return fail[StaffNoteRow](CodeNoteTooLong)
	}
	row, err := s.repo.CreateStaffNote(ctx, businessID, authorID, phone, body)
	if err != nil {
		return persist[StaffNoteRow]("create staff note", err)
	}
	author, err := s.repo.authorNameFor(ctx, authorID)
	if err != nil {
		return persist[StaffNoteRow]("resolve note author", err)
	}
	return httpx.Ok(StaffNoteRow{
		ID:        row.ID.String(),
		Author:    author,
		Body:      row.Body,
		CreatedAt: row.CreatedAt,
	}, CodeNoteCreated)
}

// Delete strips the name + phone from every order under this phone (PII removal). The orders stay in
// reports, anonymised. Staff notes about the customer are removed too. Returns not-found when the phone
// matched no rows.
func (s *service) Delete(ctx context.Context, businessID uuid.UUID, phone string) httpx.ServiceResult[struct{}] {
	phone = strings.TrimSpace(phone)
	n, err := s.repo.DeletePII(ctx, businessID, phone)
	if err != nil {
		return persist[struct{}]("delete customer", err)
	}
	if n == 0 {
		return fail[struct{}](CodeNotFound)
	}
	if _, err := s.repo.DeleteStaffNotes(ctx, businessID, phone); err != nil {
		return persist[struct{}]("delete staff notes", err)
	}
	return httpx.Ok(struct{}{}, CodeDeleted)
}

// compile-time guard: the repo contract stays satisfied.
var _ = db.ListCustomersRow{}

// escapeLike makes a search term literal inside ILIKE '%' || term || '%': a typed % or _ must not act as a
// wildcard (QA CU-09) — otherwise searching "%" lists every customer.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

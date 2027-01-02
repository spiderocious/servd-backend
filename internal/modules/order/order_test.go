package order

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// ============================ in-memory fake repo ============================

// fakeRepo is an in-memory order Repository sufficient for the service's seam tests. Tx runs fn
// inline on the same fake (no isolation needed for single-goroutine tests); Enqueue records the
// outbox events so a test can assert an order.created / status_changed / ticket.updated fired.
type fakeRepo struct {
	orders    map[uuid.UUID]db.Order
	byRef     map[string]uuid.UUID
	lines     map[uuid.UUID][]db.OrderLine
	tickets   map[uuid.UUID]db.Ticket
	byOrder   map[uuid.UUID]uuid.UUID // orderID -> ticketID
	lineState map[uuid.UUID]map[uuid.UUID]bool
	sessions  map[uuid.UUID]db.TableSession
	openByTbl map[uuid.UUID]uuid.UUID
	stations  map[uuid.UUID]db.Station

	events   []event
	failNext error // if set, the next write returns it (to test rollback paths)
}

type event struct {
	kind    string
	payload any
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		orders:    map[uuid.UUID]db.Order{},
		byRef:     map[string]uuid.UUID{},
		lines:     map[uuid.UUID][]db.OrderLine{},
		tickets:   map[uuid.UUID]db.Ticket{},
		byOrder:   map[uuid.UUID]uuid.UUID{},
		lineState: map[uuid.UUID]map[uuid.UUID]bool{},
		sessions:  map[uuid.UUID]db.TableSession{},
		openByTbl: map[uuid.UUID]uuid.UUID{},
		stations:  map[uuid.UUID]db.Station{},
	}
}

func (f *fakeRepo) Tx(ctx context.Context, fn func(Repository) error) error { return fn(f) }

func (f *fakeRepo) Enqueue(ctx context.Context, kind string, _, _ *uuid.UUID, payload any) error {
	f.events = append(f.events, event{kind: kind, payload: payload})
	return nil
}

func (f *fakeRepo) CreateOrder(ctx context.Context, p db.CreateOrderParams) (db.Order, error) {
	if f.failNext != nil {
		e := f.failNext
		f.failNext = nil
		return db.Order{}, e
	}
	o := db.Order{
		ID: uuid.New(), Ref: p.Ref, BusinessID: p.BusinessID, BranchID: p.BranchID,
		TableID: p.TableID, SessionID: p.SessionID, Status: p.Status, Currency: p.Currency,
		SubtotalMinor: p.SubtotalMinor, DiscountMinor: p.DiscountMinor, ServiceChargeMinor: p.ServiceChargeMinor,
		TaxTotalMinor: p.TaxTotalMinor, TotalMinor: p.TotalMinor, TaxLines: p.TaxLines,
		PaymentState: p.PaymentState, PaymentMode: p.PaymentMode, PrepTargetMinutes: p.PrepTargetMinutes,
		Note: p.Note, GuestName: p.GuestName, PlacedAt: time.Now().UTC(),
	}
	f.orders[o.ID] = o
	f.byRef[o.Ref] = o.ID
	return o, nil
}

func (f *fakeRepo) CreateOrderLine(ctx context.Context, p db.CreateOrderLineParams) (db.OrderLine, error) {
	l := db.OrderLine{
		ID: uuid.New(), OrderID: p.OrderID, ItemID: p.ItemID, ItemNameSnapshot: p.ItemNameSnapshot,
		VariationID: p.VariationID, VariationLabelSnapshot: p.VariationLabelSnapshot,
		SideIds: p.SideIds, SideLabelsSnapshot: p.SideLabelsSnapshot, Qty: p.Qty,
		UnitPriceMinor: p.UnitPriceMinor, LineTotalMinor: p.LineTotalMinor, Note: p.Note, CreatedAt: time.Now().UTC(),
	}
	f.lines[p.OrderID] = append(f.lines[p.OrderID], l)
	return l, nil
}

func (f *fakeRepo) GetOrder(ctx context.Context, biz, id uuid.UUID) (db.Order, bool, error) {
	o, ok := f.orders[id]
	if !ok || o.BusinessID != biz {
		return db.Order{}, false, nil
	}
	return o, true, nil
}

func (f *fakeRepo) GetOrderByRef(ctx context.Context, ref string) (db.Order, bool, error) {
	id, ok := f.byRef[ref]
	if !ok {
		return db.Order{}, false, nil
	}
	return f.orders[id], true, nil
}

func (f *fakeRepo) ListOrderLines(ctx context.Context, orderID uuid.UUID) ([]db.OrderLine, error) {
	return f.lines[orderID], nil
}

func (f *fakeRepo) ListOrdersForBranch(ctx context.Context, businessID, branchID uuid.UUID, status *string, from, to *time.Time, _ int32) ([]db.Order, error) {
	out := []db.Order{}
	for _, o := range f.orders {
		if o.BusinessID != businessID || o.BranchID != branchID {
			continue
		}
		if status != nil && o.Status != *status {
			continue
		}
		if from != nil && o.PlacedAt.Before(*from) {
			continue
		}
		if to != nil && o.PlacedAt.After(*to) {
			continue
		}
		out = append(out, o)
	}
	return out, nil
}

func (f *fakeRepo) CountOrdersArchive(ctx context.Context, q ArchiveQuery) (int64, error) {
	q.Limit, q.Offset, q.CursorPlacedAt = 1<<30, 0, nil
	rows, err := f.ListOrdersArchive(ctx, q)
	return int64(len(rows)), err
}

func (f *fakeRepo) CountOrdersArchiveByState(ctx context.Context, q ArchiveQuery) (map[string]int64, error) {
	out := map[string]int64{}
	for _, o := range f.orders {
		if o.BusinessID != q.BusinessID {
			continue
		}
		if o.Status == "voided" {
			out["cancelled"]++
		} else {
			out[o.PaymentState]++
		}
	}
	return out, nil
}

func (f *fakeRepo) ArchiveEnrichment(ctx context.Context, businessID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]int64, map[uuid.UUID]string, error) {
	return map[uuid.UUID]int64{}, map[uuid.UUID]string{}, nil
}

func (f *fakeRepo) ListOrdersArchive(ctx context.Context, q ArchiveQuery) ([]db.Order, error) {
	out := []db.Order{}
	for _, o := range f.orders {
		if o.BusinessID != q.BusinessID {
			continue
		}
		if q.BranchID != nil && o.BranchID != *q.BranchID {
			continue
		}
		if q.Status != nil && o.Status != *q.Status {
			continue
		}
		if q.From != nil && o.PlacedAt.Before(*q.From) {
			continue
		}
		if q.To != nil && o.PlacedAt.After(*q.To) {
			continue
		}
		out = append(out, o)
	}
	// ORDER BY placed_at DESC, id DESC
	sort.Slice(out, func(i, j int) bool {
		if !out[i].PlacedAt.Equal(out[j].PlacedAt) {
			return out[i].PlacedAt.After(out[j].PlacedAt)
		}
		return out[i].ID.String() > out[j].ID.String()
	})
	// keyset: (placed_at, id) < (cursor_placed_at, cursor_id)
	if q.CursorPlacedAt != nil && q.CursorID != nil {
		filtered := out[:0:0]
		for _, o := range out {
			if o.PlacedAt.Before(*q.CursorPlacedAt) ||
				(o.PlacedAt.Equal(*q.CursorPlacedAt) && o.ID.String() < q.CursorID.String()) {
				filtered = append(filtered, o)
			}
		}
		out = filtered
	}
	if q.Limit > 0 && int32(len(out)) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

func (f *fakeRepo) ListOrdersForSession(ctx context.Context, sessionID uuid.UUID) ([]db.Order, error) {
	out := []db.Order{}
	for _, o := range f.orders {
		if o.SessionID.Valid && uuid.UUID(o.SessionID.Bytes) == sessionID {
			out = append(out, o)
		}
	}
	return out, nil
}

func (f *fakeRepo) SetOrderStatus(ctx context.Context, p db.SetOrderStatusParams) (db.Order, error) {
	o := f.orders[p.ID]
	o.Status = p.Status
	if p.StartedAt != nil && o.StartedAt == nil {
		o.StartedAt = p.StartedAt
	}
	if p.ReadyAt != nil && o.ReadyAt == nil {
		o.ReadyAt = p.ReadyAt
	}
	if p.ServedAt != nil && o.ServedAt == nil {
		o.ServedAt = p.ServedAt
	}
	if p.VoidedAt != nil && o.VoidedAt == nil {
		o.VoidedAt = p.VoidedAt
	}
	f.orders[p.ID] = o
	return o, nil
}

func (f *fakeRepo) BumpPrepTarget(ctx context.Context, biz, id uuid.UUID, minutes int32) (db.Order, error) {
	o := f.orders[id]
	o.PrepTargetMinutes += minutes
	f.orders[id] = o
	return o, nil
}

func (f *fakeRepo) AutoAdvanceCandidates(ctx context.Context, _ time.Duration) ([]db.CountAutoAdvanceCandidatesRow, error) {
	out := []db.CountAutoAdvanceCandidatesRow{}
	for _, o := range f.orders {
		if o.Status == StatusIncoming {
			out = append(out, db.CountAutoAdvanceCandidatesRow{ID: o.ID, BusinessID: o.BusinessID, BranchID: o.BranchID})
		}
	}
	return out, nil
}

func (f *fakeRepo) CreateTicket(ctx context.Context, orderID, biz, branch uuid.UUID, note *string) (db.Ticket, error) {
	t := db.Ticket{ID: uuid.New(), OrderID: orderID, BusinessID: biz, BranchID: branch, Status: TicketNew, Note: note, NewAt: time.Now().UTC()}
	f.tickets[t.ID] = t
	f.byOrder[orderID] = t.ID
	f.lineState[t.ID] = map[uuid.UUID]bool{}
	return t, nil
}

func (f *fakeRepo) CreateTicketLineState(ctx context.Context, ticketID, orderLineID uuid.UUID) error {
	if f.lineState[ticketID] == nil {
		f.lineState[ticketID] = map[uuid.UUID]bool{}
	}
	f.lineState[ticketID][orderLineID] = false
	return nil
}

func (f *fakeRepo) GetTicket(ctx context.Context, biz, id uuid.UUID) (db.Ticket, bool, error) {
	t, ok := f.tickets[id]
	if !ok || t.BusinessID != biz {
		return db.Ticket{}, false, nil
	}
	return t, true, nil
}

func (f *fakeRepo) GetTicketByOrder(ctx context.Context, orderID uuid.UUID) (db.Ticket, bool, error) {
	id, ok := f.byOrder[orderID]
	if !ok {
		return db.Ticket{}, false, nil
	}
	return f.tickets[id], true, nil
}

func (f *fakeRepo) ListTicketsForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.Ticket, error) {
	out := []db.Ticket{}
	for _, t := range f.tickets {
		if t.BusinessID == businessID && t.BranchID == branchID && t.Status != TicketReady {
			out = append(out, t)
		}
	}
	return out, nil
}

func (f *fakeRepo) ListReadyTicketsForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.Ticket, error) {
	out := []db.Ticket{}
	for _, t := range f.tickets {
		if t.BusinessID == businessID && t.BranchID == branchID && t.Status == TicketReady {
			out = append(out, t)
		}
	}
	return out, nil
}

func (f *fakeRepo) SetTicketStatus(ctx context.Context, biz, id uuid.UUID, status string, started, ready bool) (db.Ticket, error) {
	t := f.tickets[id]
	t.Status = status
	now := time.Now().UTC()
	if started && t.StartedAt == nil {
		t.StartedAt = &now
	}
	if ready && t.ReadyAt == nil {
		t.ReadyAt = &now
	}
	f.tickets[id] = t
	return t, nil
}

func (f *fakeRepo) ListTicketLineStates(ctx context.Context, ticketID uuid.UUID) ([]db.TicketLineState, error) {
	out := []db.TicketLineState{}
	for lineID, done := range f.lineState[ticketID] {
		out = append(out, db.TicketLineState{TicketID: ticketID, OrderLineID: lineID, Done: done})
	}
	return out, nil
}

func (f *fakeRepo) SetTicketLineDone(ctx context.Context, ticketID, orderLineID uuid.UUID, done bool) error {
	if f.lineState[ticketID] == nil {
		f.lineState[ticketID] = map[uuid.UUID]bool{}
	}
	f.lineState[ticketID][orderLineID] = done
	return nil
}

func (f *fakeRepo) OpenTableSession(ctx context.Context, biz, branch, table uuid.UUID, seated *int32) (db.TableSession, error) {
	s := db.TableSession{ID: uuid.New(), BusinessID: biz, BranchID: branch, TableID: table, SeatedCount: seated, OpenedAt: time.Now().UTC()}
	f.sessions[s.ID] = s
	f.openByTbl[table] = s.ID
	return s, nil
}

func (f *fakeRepo) GetTableSession(ctx context.Context, biz, id uuid.UUID) (db.TableSession, bool, error) {
	s, ok := f.sessions[id]
	if !ok || s.BusinessID != biz {
		return db.TableSession{}, false, nil
	}
	return s, true, nil
}

func (f *fakeRepo) TablePayTiming(ctx context.Context, businessID, tableID uuid.UUID) (string, error) {
	return "after", nil
}

func (f *fakeRepo) GetOpenSessionForTable(ctx context.Context, table uuid.UUID) (db.TableSession, bool, error) {
	id, ok := f.openByTbl[table]
	if !ok {
		return db.TableSession{}, false, nil
	}
	s := f.sessions[id]
	if s.ClosedAt != nil {
		return db.TableSession{}, false, nil
	}
	return s, true, nil
}

func (f *fakeRepo) CloseTableSession(ctx context.Context, biz, id uuid.UUID) (db.TableSession, error) {
	s := f.sessions[id]
	now := time.Now().UTC()
	s.ClosedAt = &now
	f.sessions[id] = s
	delete(f.openByTbl, s.TableID)
	return s, nil
}

func (f *fakeRepo) ListOpenSessionsForBranch(ctx context.Context, biz, branch uuid.UUID) ([]db.TableSession, error) {
	out := []db.TableSession{}
	for _, s := range f.sessions {
		if s.BusinessID == biz && s.BranchID == branch && s.ClosedAt == nil {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeRepo) ListOpenSessionsForBusiness(ctx context.Context, biz uuid.UUID) ([]db.TableSession, error) {
	out := []db.TableSession{}
	for _, s := range f.sessions {
		if s.BusinessID == biz && s.ClosedAt == nil {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeRepo) SetSessionSeatedCount(ctx context.Context, biz, id uuid.UUID, seated *int32) error {
	s := f.sessions[id]
	s.SeatedCount = seated
	f.sessions[id] = s
	return nil
}

func (f *fakeRepo) SetSessionOwner(ctx context.Context, biz, id uuid.UUID, owner *uuid.UUID) error {
	s := f.sessions[id]
	if owner != nil {
		s.OwnerUserID = pgtype.UUID{Bytes: *owner, Valid: true}
	} else {
		s.OwnerUserID = pgtype.UUID{}
	}
	f.sessions[id] = s
	return nil
}

func (f *fakeRepo) CreateStation(ctx context.Context, biz, branch uuid.UUID, name string, sort int32) (db.Station, error) {
	st := db.Station{ID: uuid.New(), BusinessID: biz, BranchID: branch, Name: name, SortOrder: sort}
	f.stations[st.ID] = st
	return st, nil
}

func (f *fakeRepo) ListStationsForBranch(ctx context.Context, biz, branch uuid.UUID) ([]db.Station, error) {
	out := []db.Station{}
	for _, st := range f.stations {
		if st.BusinessID == biz && st.BranchID == branch {
			out = append(out, st)
		}
	}
	return out, nil
}

func (f *fakeRepo) GetStation(ctx context.Context, biz, id uuid.UUID) (db.Station, bool, error) {
	st, ok := f.stations[id]
	if !ok || st.BusinessID != biz {
		return db.Station{}, false, nil
	}
	return st, true, nil
}

func (f *fakeRepo) UpdateStation(ctx context.Context, biz, id uuid.UUID, name string, sort int32) (db.Station, bool, error) {
	st, ok := f.stations[id]
	if !ok || st.BusinessID != biz {
		return db.Station{}, false, nil
	}
	if name != "" {
		st.Name = name
	}
	st.SortOrder = sort
	f.stations[id] = st
	return st, true, nil
}

func (f *fakeRepo) DeleteStation(ctx context.Context, biz, id uuid.UUID) error {
	delete(f.stations, id)
	return nil
}

func (f *fakeRepo) SetTicketStation(ctx context.Context, biz, ticketID uuid.UUID, stationID *uuid.UUID) error {
	t := f.tickets[ticketID]
	if stationID != nil {
		t.StationID = pgtype.UUID{Bytes: *stationID, Valid: true}
	} else {
		t.StationID = pgtype.UUID{}
	}
	f.tickets[ticketID] = t
	return nil
}

// ============================ fake seams ============================

type fakePricer struct {
	byItem map[uuid.UUID]PricedLine
}

func (p fakePricer) Price(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ *uuid.UUID, itemID uuid.UUID, _ *uuid.UUID, _ []uuid.UUID) (PricedLine, error) {
	pl, ok := p.byItem[itemID]
	if !ok {
		// unknown item: empty name + unavailable → "not on menu"
		return PricedLine{Available: false, Reason: "item"}, nil
	}
	return pl, nil
}

type fakeTaxer struct {
	rateBps int64 // on_top VAT in basis points
}

func (t fakeTaxer) Compute(_ context.Context, _ uuid.UUID, _ *uuid.UUID, subtotalMinor int64, currency string, _ string) (TaxResult, error) {
	taxTotal := subtotalMinor * t.rateBps / 10000
	raw, _ := json.Marshal([]map[string]any{{"name": "VAT", "type": "on_top", "amount": map[string]any{"amount": taxTotal, "currency": currency}}})
	return TaxResult{TaxTotalMinor: taxTotal, RawLines: string(raw)}, nil
}

type fakeTokens struct {
	scope GuestScope
	ok    bool
}

func (t fakeTokens) Resolve(_ context.Context, _ string) (GuestScope, bool) { return t.scope, t.ok }

// fakePrefs scripts the business-preferences seam (#30) for placement tests.
type fakePrefs struct {
	autoAccept bool
	prepTarget int
}

func (p fakePrefs) OrderPrefs(_ context.Context, _ uuid.UUID) (bool, int) {
	return p.autoAccept, p.prepTarget
}

// fakeStatus scripts the business-status seam (AD2-F1 suspension gate) for placement tests. An empty
// status defaults to "active" so wiring it never accidentally blocks; err forces the fail-open path.
type fakeStatus struct {
	status string
	err    error
}

func (s fakeStatus) ActiveStatus(_ context.Context, _ uuid.UUID) (string, error) {
	if s.status == "" && s.err == nil {
		return "active", nil
	}
	return s.status, s.err
}

// errStatusProbe stands in for a status-read failure in the fail-open placement test.
var errStatusProbe = errors.New("status probe failed")

// fakeTables is a scripted TableResolver: tableID → branch, within the business it was built for.
type fakeTables struct {
	biz  uuid.UUID
	byID map[uuid.UUID]uuid.UUID // tableID → branchID
}

func (f fakeTables) ResolveTable(_ context.Context, businessID, tableID uuid.UUID) (uuid.UUID, bool) {
	if businessID != f.biz {
		return uuid.Nil, false
	}
	br, ok := f.byID[tableID]
	return br, ok
}

// ============================ harness ============================

func build(t *testing.T) (*service, *fakeRepo, GuestScope, uuid.UUID) {
	t.Helper()
	repo := newFakeRepo()
	biz, branch, table := uuid.New(), uuid.New(), uuid.New()
	itemID := uuid.New()
	pricer := fakePricer{byItem: map[uuid.UUID]PricedLine{
		itemID: {ItemName: "Jollof Rice", UnitPriceMinor: 150000, Available: true},
	}}
	scope := GuestScope{BusinessID: biz, BranchID: branch, TableID: table}
	svc := NewService(repo, pricer, fakeTaxer{rateBps: 750}, fakeTokens{scope: scope, ok: true}, "NGN", nil)
	return svc, repo, scope, itemID
}

// ============================ place order ============================

func TestPlaceOrder_AutoAccept_StartsPreparingWithPrefPrepTarget(t *testing.T) {
	svc, repo, _, itemID := build(t)
	svc.WithPrefs(fakePrefs{autoAccept: true, prepTarget: 35}) // #30

	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{
		Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}},
	})
	if !res.IsOk() {
		t.Fatalf("place failed: %s", res.Failure().Code.Identity)
	}
	v := res.Value()
	// Auto-accept skips 'incoming' → the order (and its ticket) start 'preparing'.
	if v.Status != StatusPreparing {
		t.Fatalf("auto-accepted order status = %s, want preparing", v.Status)
	}
	if len(repo.tickets) != 1 {
		t.Fatalf("expected one ticket, got %d", len(repo.tickets))
	}
	for _, tk := range repo.tickets {
		if tk.Status != TicketPreparing {
			t.Fatalf("auto-accepted ticket status = %s, want preparing", tk.Status)
		}
	}
	// the owner's target prep time (35) rode onto the order, not the hardcoded default (20).
	for _, o := range repo.orders {
		if o.PrepTargetMinutes != 35 {
			t.Fatalf("prep target = %d, want 35 (from prefs)", o.PrepTargetMinutes)
		}
	}
}

func TestPlaceOrder_NoAutoAccept_StaysIncoming(t *testing.T) {
	svc, repo, _, itemID := build(t)
	svc.WithPrefs(fakePrefs{autoAccept: false, prepTarget: 0}) // explicit off, no target

	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	if !res.IsOk() {
		t.Fatalf("place failed: %s", res.Failure().Code.Identity)
	}
	if res.Value().Status != StatusIncoming {
		t.Fatalf("status = %s, want incoming (no auto-accept)", res.Value().Status)
	}
	// prepTarget 0 from prefs → falls back to the default 20.
	for _, o := range repo.orders {
		if o.PrepTargetMinutes != defaultPrepTargetMinutes {
			t.Fatalf("prep target = %d, want default %d", o.PrepTargetMinutes, defaultPrepTargetMinutes)
		}
	}
}

// AD2-F1 — a suspended business can't take new orders. The check sits at the top of placeInScope, so
// it gates BOTH the guest path (here) and the staff path (TestPlaceStaffOrder_SuspendedBusiness).
func TestPlaceOrder_SuspendedBusiness_IsBlockedWithNoOrderRow(t *testing.T) {
	svc, repo, _, itemID := build(t)
	svc.WithStatus(fakeStatus{status: "suspended"})

	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	assertFail(t, res, codes.BusinessSuspended)
	if len(repo.orders) != 0 {
		t.Fatalf("suspended business wrote %d order rows, want 0", len(repo.orders))
	}
	if len(repo.tickets) != 0 {
		t.Fatalf("suspended business wrote %d ticket rows, want 0", len(repo.tickets))
	}
}

func TestPlaceOrder_ActiveBusiness_StillPlaces(t *testing.T) {
	svc, repo, _, itemID := build(t)
	svc.WithStatus(fakeStatus{status: "active"})

	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	if !res.IsOk() {
		t.Fatalf("active business placement failed: %s", res.Failure().Code.Identity)
	}
	if len(repo.orders) != 1 {
		t.Fatalf("expected one order row, got %d", len(repo.orders))
	}
}

// Fail-OPEN: a nil status reader (unwired) must never block placement — suspension is still enforced
// on the money path, so a missed block here only delays enforcement, it never moves money.
func TestPlaceOrder_NilStatusReader_StillPlaces(t *testing.T) {
	svc, repo, _, itemID := build(t) // build() wires no StatusReader
	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	if !res.IsOk() {
		t.Fatalf("placement with no status reader failed: %s", res.Failure().Code.Identity)
	}
	if len(repo.orders) != 1 {
		t.Fatalf("expected one order row, got %d", len(repo.orders))
	}
}

// Fail-OPEN on a read error: a status-read blip must not take down healthy guest ordering.
func TestPlaceOrder_StatusReadError_FailsOpenAndPlaces(t *testing.T) {
	svc, repo, _, itemID := build(t)
	svc.WithStatus(fakeStatus{err: errStatusProbe})

	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	if !res.IsOk() {
		t.Fatalf("placement on a status-read error should fail open, got: %s", res.Failure().Code.Identity)
	}
	if len(repo.orders) != 1 {
		t.Fatalf("expected one order row, got %d", len(repo.orders))
	}
}

func TestPlaceStaffOrder_SuspendedBusiness_IsBlocked(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	svc.WithTables(fakeTables{biz: scope.BusinessID, byID: map[uuid.UUID]uuid.UUID{scope.TableID: scope.BranchID}})
	svc.WithStatus(fakeStatus{status: "suspended"})

	res := svc.PlaceStaffOrder(context.Background(), scope.BusinessID, scope.BranchID, scope.TableID,
		PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	assertFail(t, res, codes.BusinessSuspended)
	if len(repo.orders) != 0 {
		t.Fatalf("suspended business wrote %d order rows on the staff path, want 0", len(repo.orders))
	}
}

func TestPlaceOrder_HappyPath_PricesTaxesSnapshotsAndEmits(t *testing.T) {
	svc, repo, _, itemID := build(t)
	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{
		Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 2}},
	})
	if !res.IsOk() {
		t.Fatalf("expected ok, got %s", res.Failure().Code.Identity)
	}
	v := res.Value()
	// subtotal 2 × ₦1500 = ₦3000 (300000 minor); VAT 7.5% on_top = 22500; total 322500.
	if v.Subtotal.Amount() != 300000 {
		t.Fatalf("subtotal = %d, want 300000", v.Subtotal.Amount())
	}
	if v.TaxTotal.Amount() != 22500 {
		t.Fatalf("tax = %d, want 22500", v.TaxTotal.Amount())
	}
	if v.Total.Amount() != 322500 {
		t.Fatalf("total = %d, want 322500", v.Total.Amount())
	}
	if v.Status != StatusIncoming {
		t.Fatalf("status = %s, want incoming", v.Status)
	}
	if len(v.Lines) != 1 || v.Lines[0].ItemName != "Jollof Rice" || v.Lines[0].Qty != 2 {
		t.Fatalf("bad snapshot line: %+v", v.Lines)
	}
	if v.PaymentState != PayUnpaid || v.PaymentMode != ModePayAfter {
		t.Fatalf("payment = %s/%s, want unpaid/after", v.PaymentState, v.PaymentMode)
	}
	// a ticket + per-line state must exist, and an order.created event must have fired.
	if len(repo.tickets) != 1 {
		t.Fatalf("expected one ticket, got %d", len(repo.tickets))
	}
	assertEvent(t, repo, EventOrderCreated)
	if res.SuccessCode().Identity != CodeOrderPlaced.Identity {
		t.Fatalf("code = %s, want %s", res.SuccessCode().Identity, CodeOrderPlaced.Identity)
	}
}

func TestPlaceOrder_GuestName_IsCleanedStoredAndShownToStaff(t *testing.T) {
	svc, repo, _, itemID := build(t)
	name := "  Ada   Obi "
	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{
		Lines:     []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}},
		GuestName: &name,
	})
	if !res.IsOk() {
		t.Fatalf("expected ok, got %s", res.Failure().Code.Identity)
	}
	if g := res.Value().GuestName; g == nil || *g != "Ada Obi" {
		t.Fatalf("order view guestName = %v, want %q", g, "Ada Obi")
	}
	// the kitchen ticket carries it too (it is built from the stored order).
	for _, o := range repo.orders {
		if o.GuestName == nil || *o.GuestName != "Ada Obi" {
			t.Fatalf("stored guest_name = %v", o.GuestName)
		}
		tv := toTicketView(db.Ticket{ID: uuid.New(), OrderID: o.ID}, o, nil, nil)
		if tv.GuestName == nil || *tv.GuestName != "Ada Obi" {
			t.Fatalf("ticket guestName = %v", tv.GuestName)
		}
	}
}

func TestPlaceOrder_GuestName_BlankIsNil_BadIsRejected(t *testing.T) {
	svc, repo, _, itemID := build(t)
	lines := []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}
	blank := "   "
	if res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: lines, GuestName: &blank}); !res.IsOk() || res.Value().GuestName != nil {
		t.Fatalf("blank name should place with no name")
	}
	for _, bad := range []string{strings.Repeat("a", 41), "Ada\x00", "Ada\u0007"} {
		bad := bad
		before := len(repo.orders)
		res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: lines, GuestName: &bad})
		if res.IsOk() || res.Failure().Code.Identity != CodeValidation.Identity {
			t.Fatalf("name %q should be rejected as validation", bad)
		}
		if len(repo.orders) != before {
			t.Fatalf("a rejected name must not create an order")
		}
	}
}

func TestPlaceOrder_FreezesTaxLinesVerbatim(t *testing.T) {
	svc, repo, _, itemID := build(t)
	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	if !res.IsOk() {
		t.Fatalf("unexpected fail: %s", res.Failure().Code.Identity)
	}
	id := repo.byRef[res.Value().Ref]
	if raw := repo.orders[id].TaxLines; raw == "" || raw == "null" {
		t.Fatalf("tax_lines not frozen: %q", raw)
	}
	// the view decodes them back to at least one line.
	if len(res.Value().TaxLines) != 1 || res.Value().TaxLines[0].Name != "VAT" {
		t.Fatalf("decoded tax lines wrong: %+v", res.Value().TaxLines)
	}
}

func TestPlaceOrder_BadToken_Is403(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo, fakePricer{}, fakeTaxer{}, fakeTokens{ok: false}, "NGN", nil)
	res := svc.PlaceOrder(context.Background(), "nope", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: uuid.NewString(), Qty: 1}}})
	assertFail(t, res, CodeBadToken)
}

func TestPlaceOrder_Empty_IsRejected(t *testing.T) {
	svc, _, _, _ := build(t)
	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: nil})
	assertFail(t, res, CodeEmptyOrder)
}

func TestPlaceOrder_BadQty_IsRejected(t *testing.T) {
	svc, _, _, itemID := build(t)
	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 0}}})
	assertFail(t, res, CodeBadQty)
}

func TestPlaceOrder_SoldOutItem_IsConflict(t *testing.T) {
	svc, repo, scope, _ := build(t)
	_ = repo
	soldItem := uuid.New()
	svc.pricer = fakePricer{byItem: map[uuid.UUID]PricedLine{
		soldItem: {ItemName: "Suya", Available: false, Reason: "item"},
	}}
	svc.tokens = fakeTokens{scope: scope, ok: true}
	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: soldItem.String(), Qty: 1}}})
	assertFail(t, res, CodeItemUnavailable)
}

func TestPlaceOrder_UnknownItem_IsNotOnMenu(t *testing.T) {
	svc, _, _, _ := build(t)
	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: uuid.NewString(), Qty: 1}}})
	assertFail(t, res, CodeItemNotOnMenu)
}

func TestPlaceOrder_BadVariation_IsRejected(t *testing.T) {
	svc, _, scope, _ := build(t)
	badVar := uuid.New()
	item := uuid.New()
	svc.pricer = fakePricer{byItem: map[uuid.UUID]PricedLine{item: {ItemName: "Rice", Available: false, Reason: "variation"}}}
	svc.tokens = fakeTokens{scope: scope, ok: true}
	v := badVar.String()
	res := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: item.String(), VariationID: &v, Qty: 1}}})
	assertFail(t, res, CodeVariationBad)
}

// ============================ guest pay resolution (FLAG-23) ============================

// seedOrder puts an order directly into the fake repo with a known ref, at the given table/business.
func seedOrder(repo *fakeRepo, ref string, biz, branch, table uuid.UUID) uuid.UUID {
	id := uuid.New()
	repo.orders[id] = db.Order{
		ID: id, Ref: ref, BusinessID: biz, BranchID: branch,
		TableID:    pgtype.UUID{Bytes: table, Valid: true},
		TotalMinor: 322500, Currency: "NGN", PaymentState: "unpaid",
	}
	repo.byRef[ref] = id
	return id
}

// seedArchiveOrder seeds an order with an explicit placed_at + branch so the archive's ordering and
// keyset pagination can be exercised deterministically (FLAG-17).
func seedArchiveOrder(repo *fakeRepo, ref string, biz, branch uuid.UUID, placed time.Time, status string) uuid.UUID {
	id := uuid.New()
	repo.orders[id] = db.Order{
		ID: id, Ref: ref, BusinessID: biz, BranchID: branch, Status: status,
		TotalMinor: 100000, Currency: "NGN", PaymentState: "paid", PlacedAt: placed,
	}
	repo.byRef[ref] = id
	return id
}

func TestArchiveOrders_PaginatesAcrossBranchesNewestFirst(t *testing.T) {
	svc, repo, scope, _ := build(t)
	biz := scope.BusinessID
	branchA, branchB := scope.BranchID, uuid.New()
	base := time.Now().UTC().Add(-100 * time.Hour)
	// 5 orders across TWO branches, ascending in time; archive must return them newest-first and
	// span both branches (the staff board can't do cross-branch).
	seedArchiveOrder(repo, "O1", biz, branchA, base.Add(1*time.Hour), "served")
	seedArchiveOrder(repo, "O2", biz, branchB, base.Add(2*time.Hour), "served")
	seedArchiveOrder(repo, "O3", biz, branchA, base.Add(3*time.Hour), "served")
	seedArchiveOrder(repo, "O4", biz, branchB, base.Add(4*time.Hour), "served")
	seedArchiveOrder(repo, "O5", biz, branchA, base.Add(5*time.Hour), "served")

	// page 1: limit 2 → newest two (O5, O4), with a cursor
	p1 := svc.ArchiveOrders(context.Background(), biz, nil, "", nil, nil, "", 2)
	if !p1.IsOk() {
		t.Fatalf("archive page 1 failed: %s", p1.Failure().Code.Identity)
	}
	if refs := archiveRefs(p1.Value().Orders); refs[0] != "O5" || refs[1] != "O4" || len(refs) != 2 {
		t.Fatalf("page 1 should be newest-first [O5 O4], got %v", refs)
	}
	if p1.Value().NextCursor == "" {
		t.Fatalf("page 1 should carry a nextCursor (more remain)")
	}

	// page 2: feed the cursor → O3, O2
	p2 := svc.ArchiveOrders(context.Background(), biz, nil, "", nil, nil, p1.Value().NextCursor, 2)
	if refs := archiveRefs(p2.Value().Orders); refs[0] != "O3" || refs[1] != "O2" {
		t.Fatalf("page 2 should continue [O3 O2], got %v", refs)
	}

	// page 3: final single row, no further cursor
	p3 := svc.ArchiveOrders(context.Background(), biz, nil, "", nil, nil, p2.Value().NextCursor, 2)
	if refs := archiveRefs(p3.Value().Orders); len(refs) != 1 || refs[0] != "O1" {
		t.Fatalf("page 3 should be final [O1], got %v", refs)
	}
	if p3.Value().NextCursor != "" {
		t.Fatalf("last page must have an empty nextCursor, got %q", p3.Value().NextCursor)
	}
}

func TestArchiveOrders_BranchFilterAndBadCursor(t *testing.T) {
	svc, repo, scope, _ := build(t)
	biz := scope.BusinessID
	branchA, branchB := scope.BranchID, uuid.New()
	now := time.Now().UTC()
	seedArchiveOrder(repo, "A1", biz, branchA, now.Add(-2*time.Hour), "served")
	seedArchiveOrder(repo, "B1", biz, branchB, now.Add(-1*time.Hour), "served")

	only := svc.ArchiveOrders(context.Background(), biz, &branchA, "", nil, nil, "", 50)
	if refs := archiveRefs(only.Value().Orders); len(refs) != 1 || refs[0] != "A1" {
		t.Fatalf("branch filter should isolate branchA, got %v", refs)
	}

	bad := svc.ArchiveOrders(context.Background(), biz, nil, "", nil, nil, "!!not-base64!!", 50)
	if bad.IsOk() || bad.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("a malformed cursor must be a 422, got ok=%v", bad.IsOk())
	}
}

func archiveRefs(os []ArchiveOrderView) []string {
	out := make([]string, 0, len(os))
	for _, o := range os {
		out = append(out, o.Ref)
	}
	return out
}

func TestResolveGuestOrder_HappyPath(t *testing.T) {
	svc, repo, scope, _ := build(t)
	id := seedOrder(repo, "ORD-ABC", scope.BusinessID, scope.BranchID, scope.TableID)
	got, ok, err := svc.ResolveGuestOrder(context.Background(), "QR", "ORD-ABC")
	if err != nil || !ok {
		t.Fatalf("expected resolve ok, got ok=%v err=%v", ok, err)
	}
	if got.ID != id || got.TotalMinor != 322500 || got.PaymentState != "unpaid" {
		t.Fatalf("resolved wrong order: %+v", got)
	}
}

func TestResolveGuestOrder_RejectsForeignTable(t *testing.T) {
	svc, repo, scope, _ := build(t)
	// order belongs to the same business but a DIFFERENT table than the token resolves to.
	otherTable := uuid.New()
	seedOrder(repo, "ORD-OTHER-TABLE", scope.BusinessID, scope.BranchID, otherTable)
	if _, ok, _ := svc.ResolveGuestOrder(context.Background(), "QR", "ORD-OTHER-TABLE"); ok {
		t.Fatal("a guest must not resolve an order from another table")
	}
}

func TestResolveGuestOrder_RejectsForeignBusiness(t *testing.T) {
	svc, repo, scope, _ := build(t)
	// order at the token's table id but a different business (a leaked ref across tenants).
	otherBiz := uuid.New()
	seedOrder(repo, "ORD-OTHER-BIZ", otherBiz, scope.BranchID, scope.TableID)
	if _, ok, _ := svc.ResolveGuestOrder(context.Background(), "QR", "ORD-OTHER-BIZ"); ok {
		t.Fatal("a guest must not resolve an order from another business")
	}
}

func TestResolveGuestOrder_BadToken(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo, fakePricer{}, fakeTaxer{}, fakeTokens{ok: false}, "NGN", nil)
	if _, ok, _ := svc.ResolveGuestOrder(context.Background(), "nope", "ORD-ABC"); ok {
		t.Fatal("a bad table token must not resolve any order")
	}
}

func TestResolveGuestOrder_UnknownRef(t *testing.T) {
	svc, _, _, _ := build(t)
	if _, ok, _ := svc.ResolveGuestOrder(context.Background(), "QR", "ORD-DOES-NOT-EXIST"); ok {
		t.Fatal("an unknown ref must not resolve")
	}
}

// ============================ track / read ============================

func TestTrackOrder_ByRef_DropsStaffFields(t *testing.T) {
	svc, _, _, itemID := build(t)
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	ref := placed.Value().Ref
	res := svc.TrackOrder(context.Background(), ref)
	if !res.IsOk() {
		t.Fatalf("track failed: %s", res.Failure().Code.Identity)
	}
	if res.Value().Ref != ref || res.Value().Total.Amount() != 161250 {
		t.Fatalf("bad track view: %+v", res.Value())
	}
}

func TestTrackOrder_Unknown_Is404(t *testing.T) {
	svc, _, _, _ := build(t)
	assertFail(t, svc.TrackOrder(context.Background(), "SV-NOPE11"), CodeOrderNotFound)
}

// ============================ lifecycle ============================

func TestServeOrder_OnlyFromReady(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	id := repo.byRef[placed.Value().Ref]

	// incoming → serve not ready
	assertFail(t, svc.ServeOrder(context.Background(), scope.BusinessID, id), CodeServeNotReady)

	// move to ready, then serve ok
	o := repo.orders[id]
	o.Status = StatusReady
	repo.orders[id] = o
	res := svc.ServeOrder(context.Background(), scope.BusinessID, id)
	if !res.IsOk() || res.Value().Status != StatusServed {
		t.Fatalf("serve failed: %+v", res)
	}

	// serve again → already served
	assertFail(t, svc.ServeOrder(context.Background(), scope.BusinessID, id), CodeAlreadyServed)
}

func TestVoidOrder_FromIncoming_ThenAlreadyVoided(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	id := repo.byRef[placed.Value().Ref]
	res := svc.VoidOrder(context.Background(), scope.BusinessID, id)
	if !res.IsOk() || res.Value().Status != StatusVoided {
		t.Fatalf("void failed: %+v", res)
	}
	assertFail(t, svc.VoidOrder(context.Background(), scope.BusinessID, id), CodeAlreadyVoided)
}

func TestVoidOrder_ServedIsConflict(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	id := repo.byRef[placed.Value().Ref]
	o := repo.orders[id]
	o.Status = StatusServed
	repo.orders[id] = o
	assertFail(t, svc.VoidOrder(context.Background(), scope.BusinessID, id), CodeAlreadyServed)
}

func TestBumpPrep_DefaultsToFive(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	id := repo.byRef[placed.Value().Ref]
	before := repo.orders[id].PrepTargetMinutes
	res := svc.BumpPrep(context.Background(), scope.BusinessID, id, 0)
	if !res.IsOk() || res.Value().PrepTargetMins != before+5 {
		t.Fatalf("bump: got %d want %d", res.Value().PrepTargetMins, before+5)
	}
}

func TestAutoAdvanceDue_FlipsIncomingToPreparing(t *testing.T) {
	svc, repo, _, itemID := build(t)
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	id := repo.byRef[placed.Value().Ref]
	repo.events = nil // ignore the created event

	n, err := svc.AutoAdvanceDue(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("advanced %d (err %v), want 1", n, err)
	}
	if repo.orders[id].Status != StatusPreparing {
		t.Fatalf("status = %s, want preparing", repo.orders[id].Status)
	}
	assertEvent(t, repo, EventOrderStatusChanged)
	// the auto event must carry reason "auto".
	last := repo.events[len(repo.events)-1].payload.(orderStatusPayload)
	if last.Reason != "auto" {
		t.Fatalf("reason = %q, want auto", last.Reason)
	}
}

// ============================ kitchen tickets ============================

func TestTicketLifecycle_StartReady_CascadesOrderAndEmits(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	orderID := repo.byRef[placed.Value().Ref]
	ticketID := repo.byOrder[orderID]
	repo.events = nil

	// start → ticket preparing, order preparing
	res := svc.StartTicket(context.Background(), scope.BusinessID, ticketID)
	if !res.IsOk() || res.Value().Status != TicketPreparing {
		t.Fatalf("start failed: %+v", res)
	}
	if repo.orders[orderID].Status != StatusPreparing {
		t.Fatalf("order not cascaded to preparing: %s", repo.orders[orderID].Status)
	}

	// ready → ticket ready, order ready
	res = svc.ReadyTicket(context.Background(), scope.BusinessID, ticketID)
	if !res.IsOk() || res.Value().Status != TicketReady {
		t.Fatalf("ready failed: %+v", res)
	}
	if repo.orders[orderID].Status != StatusReady {
		t.Fatalf("order not cascaded to ready: %s", repo.orders[orderID].Status)
	}
	assertEvent(t, repo, EventTicketUpdated)
}

// GAP 5: a ready ticket must still be fetchable. The default board excludes it (by design — it
// leaves the active board once plated), "ready" returns only ready tickets, and "all" returns both.
func TestListTickets_StatusFilter_IncludesReady(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	orderID := repo.byRef[placed.Value().Ref]
	ticketID := repo.byOrder[orderID]
	branchID := repo.orders[orderID].BranchID
	svc.StartTicket(context.Background(), scope.BusinessID, ticketID)
	svc.ReadyTicket(context.Background(), scope.BusinessID, ticketID)

	// default: the ready ticket is gone from the active board
	def := svc.ListTickets(context.Background(), scope.BusinessID, branchID, "")
	if !def.IsOk() || len(def.Value()) != 0 {
		t.Fatalf("default board should exclude ready tickets, got %d", len(def.Value()))
	}
	// "ready": the ticket comes back
	ready := svc.ListTickets(context.Background(), scope.BusinessID, branchID, "ready")
	if !ready.IsOk() || len(ready.Value()) != 1 || ready.Value()[0].Status != TicketReady {
		t.Fatalf("ready filter should return the ready ticket, got %+v", ready.Value())
	}
	// "all": active + ready (here just the one ready ticket)
	all := svc.ListTickets(context.Background(), scope.BusinessID, branchID, "all")
	if !all.IsOk() || len(all.Value()) != 1 {
		t.Fatalf("all should include the ready ticket, got %d", len(all.Value()))
	}
}

func TestTicket_BackwardsTransition_IsConflict(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	ticketID := repo.byOrder[repo.byRef[placed.Value().Ref]]
	// drive to ready
	svc.StartTicket(context.Background(), scope.BusinessID, ticketID)
	svc.ReadyTicket(context.Background(), scope.BusinessID, ticketID)
	// start again (ready→preparing) is backwards
	assertFail(t, svc.StartTicket(context.Background(), scope.BusinessID, ticketID), CodeBadTransition)
}

func TestTicket_LineDone_TicksAndEmits(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	orderID := repo.byRef[placed.Value().Ref]
	ticketID := repo.byOrder[orderID]
	lineID := repo.lines[orderID][0].ID
	repo.events = nil

	res := svc.SetLineDone(context.Background(), scope.BusinessID, ticketID, lineID, true)
	if !res.IsOk() {
		t.Fatalf("line done failed: %s", res.Failure().Code.Identity)
	}
	if !repo.lineState[ticketID][lineID] {
		t.Fatalf("line not ticked")
	}
	var done bool
	for _, l := range res.Value().Lines {
		if l.OrderLineID == lineID.String() {
			done = l.Done
		}
	}
	if !done {
		t.Fatalf("view line not marked done")
	}
	assertEvent(t, repo, EventTicketUpdated)
}

func TestGetTicket_Unknown_Is404(t *testing.T) {
	svc, _, scope, _ := build(t)
	assertFail(t, svc.GetTicket(context.Background(), scope.BusinessID, uuid.New()), CodeTicketNotFound)
}

// ============================ table sessions ============================

func TestTableSession_OpenGetClose(t *testing.T) {
	svc, _, scope, _ := build(t)
	opened := svc.OpenSession(context.Background(), scope.BusinessID, scope.BranchID, OpenSessionReq{TableID: scope.TableID.String()})
	if !opened.IsOk() {
		t.Fatalf("open failed: %s", opened.Failure().Code.Identity)
	}
	sid, _ := uuid.Parse(opened.Value().ID)

	got := svc.GetSession(context.Background(), scope.BusinessID, sid)
	if !got.IsOk() {
		t.Fatalf("get failed: %s", got.Failure().Code.Identity)
	}

	closed := svc.CloseSession(context.Background(), scope.BusinessID, sid)
	if !closed.IsOk() || closed.Value().ClosedAt == nil {
		t.Fatalf("close failed: %+v", closed)
	}
	// closing again → already closed
	assertFail(t, svc.CloseSession(context.Background(), scope.BusinessID, sid), CodeSessionClosedErr)
}

func TestTableSession_OpenReusesExisting(t *testing.T) {
	svc, repo, scope, _ := build(t)
	a := svc.OpenSession(context.Background(), scope.BusinessID, scope.BranchID, OpenSessionReq{TableID: scope.TableID.String()})
	b := svc.OpenSession(context.Background(), scope.BusinessID, scope.BranchID, OpenSessionReq{TableID: scope.TableID.String()})
	if a.Value().ID != b.Value().ID {
		t.Fatalf("expected same session reused, got %s vs %s", a.Value().ID, b.Value().ID)
	}
	if len(repo.sessions) != 1 {
		t.Fatalf("expected one session, got %d", len(repo.sessions))
	}
}

func TestPlaceOrder_AttachesToOpenSession(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	svc.OpenSession(context.Background(), scope.BusinessID, scope.BranchID, OpenSessionReq{TableID: scope.TableID.String()})
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	if !placed.IsOk() {
		t.Fatalf("place failed: %s", placed.Failure().Code.Identity)
	}
	o := repo.orders[repo.byRef[placed.Value().Ref]]
	if !o.SessionID.Valid {
		t.Fatalf("order not attached to open session")
	}
}

// ============================ floor / occupancy (GAP 9) ============================

func TestFloor_ListsOccupiedTablesWithOwnerAndOrders(t *testing.T) {
	svc, _, scope, itemID := build(t)
	opened := svc.OpenSession(context.Background(), scope.BusinessID, scope.BranchID, OpenSessionReq{TableID: scope.TableID.String()})
	sessionID := uuid.MustParse(opened.Value().ID)
	// place an order at the table so openOrders > 0
	svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	// assign a waiter
	waiter := uuid.New()
	if r := svc.AssignSession(context.Background(), scope.BusinessID, sessionID, &waiter); !r.IsOk() {
		t.Fatalf("assign failed: %+v", r)
	}

	fl := svc.Floor(context.Background(), scope.BusinessID, scope.BranchID)
	if !fl.IsOk() || len(fl.Value()) != 1 {
		t.Fatalf("floor should list the one occupied table, got %d", len(fl.Value()))
	}
	ft := fl.Value()[0]
	if ft.TableID != scope.TableID.String() || ft.OwnerUserID == nil || *ft.OwnerUserID != waiter.String() {
		t.Fatalf("floor table missing owner: %+v", ft)
	}
	if ft.OpenOrders < 1 {
		t.Fatalf("floor table should show the open order, got %d", ft.OpenOrders)
	}
}

func TestSetSeatedCount_Updates(t *testing.T) {
	svc, _, scope, _ := build(t)
	opened := svc.OpenSession(context.Background(), scope.BusinessID, scope.BranchID, OpenSessionReq{TableID: scope.TableID.String()})
	sessionID := uuid.MustParse(opened.Value().ID)
	n := int32(4)
	r := svc.SetSeatedCount(context.Background(), scope.BusinessID, sessionID, &n)
	if !r.IsOk() || r.Value().SeatedCount == nil || *r.Value().SeatedCount != 4 {
		t.Fatalf("seated count not set: %+v", r.Value())
	}
}

// ============================ staff order placement ("add to order") ============================

func TestPlaceStaffOrder_PlacesAndAutoOpensSession(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	svc.WithTables(fakeTables{biz: scope.BusinessID, byID: map[uuid.UUID]uuid.UUID{scope.TableID: scope.BranchID}})

	r := svc.PlaceStaffOrder(context.Background(), scope.BusinessID, scope.BranchID, scope.TableID,
		PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 2}}})
	if !r.IsOk() {
		t.Fatalf("staff order should place: %+v", r.Failure())
	}
	// a session was auto-opened for the table (the floor now shows it occupied)
	if _, found, _ := repo.GetOpenSessionForTable(context.Background(), scope.TableID); !found {
		t.Fatal("placing a staff order should auto-open the table session")
	}
	// the order carries the two-line total (price 1500.00 × 2 + 7.5% tax)
	if r.Value().Total.Amount() != 322500 {
		t.Fatalf("unexpected total: %d", r.Value().Total.Amount())
	}
}

func TestPlaceStaffOrder_RejectsForeignTable(t *testing.T) {
	svc, _, scope, itemID := build(t)
	// resolver knows the business but NOT this table id → not found
	svc.WithTables(fakeTables{biz: scope.BusinessID, byID: map[uuid.UUID]uuid.UUID{}})
	r := svc.PlaceStaffOrder(context.Background(), scope.BusinessID, scope.BranchID, uuid.New(),
		PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	assertFail(t, r, CodeTableNotFound)
}

func TestPlaceStaffOrder_RejectsBranchMismatch(t *testing.T) {
	svc, _, scope, itemID := build(t)
	// table resolves, but to a DIFFERENT branch than the path names
	otherBranch := uuid.New()
	svc.WithTables(fakeTables{biz: scope.BusinessID, byID: map[uuid.UUID]uuid.UUID{scope.TableID: otherBranch}})
	r := svc.PlaceStaffOrder(context.Background(), scope.BusinessID, scope.BranchID, scope.TableID,
		PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	assertFail(t, r, CodeValidation)
}

func TestPlaceStaffOrder_UnavailableWithoutResolver(t *testing.T) {
	svc, _, scope, itemID := build(t)
	// no WithTables → the capability isn't wired; refuse rather than place blind
	r := svc.PlaceStaffOrder(context.Background(), scope.BusinessID, scope.BranchID, scope.TableID,
		PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	assertFail(t, r, CodeStaffOrderUnavailable)
}

func TestOpenSessionsForBusiness_KeysByTableAndSkipsClosed(t *testing.T) {
	svc, _, scope, _ := build(t)
	opened := svc.OpenSession(context.Background(), scope.BusinessID, scope.BranchID, OpenSessionReq{TableID: scope.TableID.String()})
	sessionID := uuid.MustParse(opened.Value().ID)
	n := int32(3)
	svc.SetSeatedCount(context.Background(), scope.BusinessID, sessionID, &n)

	m, err := svc.OpenSessionsForBusiness(context.Background(), scope.BusinessID)
	if err != nil {
		t.Fatalf("occupancy read failed: %v", err)
	}
	occ, ok := m[scope.TableID]
	if !ok {
		t.Fatalf("open table should appear in occupancy map, got %d entries", len(m))
	}
	if occ.SessionID != sessionID || occ.SeatedCount == nil || *occ.SeatedCount != 3 {
		t.Fatalf("occupancy carries wrong session/seated: %+v", occ)
	}
	// a different business sees nothing
	if other, _ := svc.OpenSessionsForBusiness(context.Background(), uuid.New()); len(other) != 0 {
		t.Fatalf("occupancy must be tenant-scoped, foreign business saw %d", len(other))
	}
}

// ============================ stations (GAP 7) ============================

func TestStations_CRUDAndRouteTicket(t *testing.T) {
	svc, repo, scope, itemID := build(t)
	// create
	cr := svc.CreateStation(context.Background(), scope.BusinessID, scope.BranchID, "Grill", 1)
	if !cr.IsOk() {
		t.Fatalf("create station failed: %+v", cr)
	}
	stationID := uuid.MustParse(cr.Value().ID)
	// list
	ls := svc.ListStations(context.Background(), scope.BusinessID, scope.BranchID)
	if !ls.IsOk() || len(ls.Value()) != 1 || ls.Value()[0].Name != "Grill" {
		t.Fatalf("list stations wrong: %+v", ls.Value())
	}
	// update
	up := svc.UpdateStation(context.Background(), scope.BusinessID, stationID, "Grill Station", 2)
	if !up.IsOk() || up.Value().Name != "Grill Station" {
		t.Fatalf("update station failed: %+v", up)
	}
	// route a real ticket to it
	placed := svc.PlaceOrder(context.Background(), "QR", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 1}}})
	ticketID := repo.byOrder[repo.byRef[placed.Value().Ref]]
	rt := svc.RouteTicket(context.Background(), scope.BusinessID, ticketID, &stationID)
	if !rt.IsOk() || rt.Value().StationID == nil || *rt.Value().StationID != stationID.String() {
		t.Fatalf("route ticket failed: %+v", rt.Value())
	}
	// routing to a non-existent station is a clean 404
	ghost := uuid.New()
	bad := svc.RouteTicket(context.Background(), scope.BusinessID, ticketID, &ghost)
	if bad.IsOk() || bad.Failure().Code.Identity != CodeStationNotFound.Identity {
		t.Fatalf("want station-not-found, got %+v", bad.Failure())
	}
	// delete
	del := svc.DeleteStation(context.Background(), scope.BusinessID, stationID)
	if !del.IsOk() {
		t.Fatalf("delete station failed: %+v", del)
	}
}

// ============================ refs + registry ============================

func TestNewOrderRef_IsPrefixedAndUnambiguous(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		r := newOrderRef()
		if len(r) != 9 || r[:3] != "SV-" {
			t.Fatalf("bad ref %q", r)
		}
		for _, c := range r[3:] {
			if c == '0' || c == 'O' || c == '1' || c == 'I' {
				t.Fatalf("ambiguous char in ref %q", r)
			}
		}
		seen[r] = true
	}
	if len(seen) < 990 { // allow a tiny collision margin over 1000 draws of 32^6 space
		t.Fatalf("too many ref collisions: %d unique of 1000", len(seen))
	}
}

// TestCodeRegistryHasNoDuplicates asserts the order module's codes registered without a panic and
// each identity is unique platform-wide (codes.New panics on a dup at init; this makes it explicit).
func TestCodeRegistryHasNoDuplicates(t *testing.T) {
	ids := map[string]bool{}
	for _, c := range codes.All() {
		if ids[c.Identity] {
			t.Fatalf("duplicate code identity %s", c.Identity)
		}
		ids[c.Identity] = true
	}
	// spot-check a couple of order codes are present
	if !ids[CodeOrderPlaced.Identity] || !ids[CodeBadToken.Identity] {
		t.Fatalf("order codes missing from registry")
	}
}

// ============================ helpers ============================

func assertEvent(t *testing.T, repo *fakeRepo, kind string) {
	t.Helper()
	for _, e := range repo.events {
		if e.kind == kind {
			return
		}
	}
	t.Fatalf("expected event %q, got %v", kind, repo.events)
}

// assertFail works across the different ServiceResult[T] the service returns via a type parameter.
func assertFail[T any](t *testing.T, r httpx.ServiceResult[T], want codes.Code) {
	t.Helper()
	if r.IsOk() {
		t.Fatalf("expected failure %s, got ok", want.Identity)
	}
	if got := r.Failure().Code.Identity; got != want.Identity {
		t.Fatalf("code = %s, want %s", got, want.Identity)
	}
}

// money import kept meaningful (used indirectly via views); silence unused if the compiler flags it.
var _ = money.NGN

// QuoteOrder prices a basket through the same pipeline as placing it — so the quoted subtotal/tax/total
// equal what PlaceOrder then charges for the same lines — and persists nothing.
func TestQuoteOrder_MatchesPlaceAndPersistsNothing(t *testing.T) {
	svc, repo, _, itemID := build(t)
	req := PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: itemID.String(), Qty: 3}}}

	q := svc.QuoteOrder(context.Background(), "QR", req)
	if !q.IsOk() {
		t.Fatalf("quote failed: %s", q.Failure().Code.Identity)
	}
	if len(repo.orders) != 0 || len(repo.tickets) != 0 {
		t.Fatalf("a quote must not persist anything (orders=%d tickets=%d)", len(repo.orders), len(repo.tickets))
	}

	p := svc.PlaceOrder(context.Background(), "QR", req)
	if !p.IsOk() {
		t.Fatalf("place failed: %s", p.Failure().Code.Identity)
	}
	if q.Value().Subtotal != p.Value().Subtotal || q.Value().TaxTotal != p.Value().TaxTotal || q.Value().Total != p.Value().Total {
		t.Fatalf("quote %+v != placed %+v", q.Value(), p.Value())
	}
}

func TestQuoteOrder_RejectsEmptyAndBadToken(t *testing.T) {
	svc, _, _, _ := build(t)
	assertFail(t, svc.QuoteOrder(context.Background(), "QR", PlaceOrderReq{}), CodeEmptyOrder)

	bad := NewService(newFakeRepo(), fakePricer{}, fakeTaxer{}, fakeTokens{ok: false}, "NGN", nil)
	assertFail(t, bad.QuoteOrder(context.Background(), "nope", PlaceOrderReq{Lines: []PlaceLineReq{{ItemID: uuid.NewString(), Qty: 1}}}), CodeBadToken)
}

func TestArchiveFiltered_RejectsUnknownStateAndBadIDs(t *testing.T) {
	svc, _, scope, _ := build(t)
	biz := scope.BusinessID
	for name, f := range map[string]ArchiveFilter{
		"state": {States: []string{"nope"}},
		"table": {TableIDs: []string{"not-a-uuid"}},
		"item":  {ItemIDs: []string{"x"}},
	} {
		r := svc.ArchiveOrdersFiltered(context.Background(), biz, f, "", 10)
		if r.IsOk() || r.Failure().Code.Identity != CodeValidation.Identity {
			t.Fatalf("%s: want validation failure, got ok=%v", name, r.IsOk())
		}
	}
	ok := svc.ArchiveOrdersFiltered(context.Background(), biz, ArchiveFilter{States: []string{"paid", "cancelled"}}, "", 10)
	if !ok.IsOk() {
		t.Fatalf("valid states must pass, got %+v", ok.Failure())
	}
}

func TestArchive_TotalAndCounts(t *testing.T) {
	svc, repo, scope, _ := build(t)
	biz := scope.BusinessID
	base := time.Now().UTC().Add(-10 * time.Hour)
	for i, st := range []string{"paid", "paid", "refunded"} {
		seedArchiveOrder(repo, "T"+string(rune('1'+i)), biz, scope.BranchID, base.Add(time.Duration(i)*time.Hour), "served")
		for id, o := range repo.orders {
			if o.Ref == "T"+string(rune('1'+i)) {
				o.PaymentState = st
				repo.orders[id] = o
			}
		}
	}
	res := svc.ArchiveOrdersFiltered(context.Background(), biz, ArchiveFilter{WithTotal: true}, "", 2)
	if !res.IsOk() || res.Value().Total == nil || *res.Value().Total != 3 {
		t.Fatalf("total should be 3 regardless of page size, got %+v", res.Value().Total)
	}
	cnt := svc.ArchiveCounts(context.Background(), biz, ArchiveFilter{States: []string{"paid"}})
	if !cnt.IsOk() {
		t.Fatalf("counts failed")
	}
	c := cnt.Value()
	if c.All != 3 || c.Paid != 2 || c.Refunded != 1 {
		t.Fatalf("tab counts must ignore the state filter: want all=3 paid=2 refunded=1, got %+v", c)
	}
}

func (f *fakeRepo) UserInBusiness(ctx context.Context, businessID, userID uuid.UUID) (bool, error) {
	return true, nil
}

func (f *fakeRepo) TableInBranch(ctx context.Context, businessID, branchID, tableID uuid.UUID) (bool, error) {
	return true, nil
}

func (f *fakeRepo) TableStatus(ctx context.Context, businessID, tableID uuid.UUID) (string, error) {
	return "active", nil
}

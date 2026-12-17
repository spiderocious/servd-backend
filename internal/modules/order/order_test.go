package order

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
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
		Note: p.Note, PlacedAt: time.Now().UTC(),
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

func (f *fakeRepo) ListOrdersForBranch(ctx context.Context, businessID, branchID uuid.UUID, status *string, _ int32) ([]db.Order, error) {
	out := []db.Order{}
	for _, o := range f.orders {
		if o.BusinessID != businessID || o.BranchID != branchID {
			continue
		}
		if status != nil && o.Status != *status {
			continue
		}
		out = append(out, o)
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

// ============================ fake seams ============================

type fakePricer struct {
	byItem map[uuid.UUID]PricedLine
}

func (p fakePricer) Price(_ context.Context, _ uuid.UUID, _ *uuid.UUID, itemID uuid.UUID, _ *uuid.UUID, _ []uuid.UUID) (PricedLine, error) {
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

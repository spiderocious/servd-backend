package order

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"log/slog"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// autoAdvanceAfter is the window a just-placed order stays 'incoming' before the worker flips it to
// 'preparing' (RFC §3d.iv). During it the register can still edit/void cleanly. The server is the
// clock — the timer the guest sees is rendered from placed_at, never a device clock.
const autoAdvanceAfter = 30 * time.Second

// maxLineQty caps a single order line's quantity (N-02): a kitchen-plausible ceiling that also keeps
// line-total int64 math well clear of overflow.
const maxLineQty = 10000

// defaultPrepTargetMinutes is the kitchen's default promise when no per-item prep time is known.
const defaultPrepTargetMinutes = 20

type service struct {
	repo     Repository
	pricer   Pricer
	taxer    Taxer
	tokens   TokenResolver
	tables   TableResolver // optional: resolves a table id → branch for the staff order path; may be nil
	prefs    PrefsReader   // optional: business preferences (#30 auto-accept + target prep); may be nil
	status   StatusReader  // optional: business tenancy status (AD2-F1 suspension gate); may be nil
	currency money.Currency
	log      *slog.Logger
}

// NewService composes the order service. currency is the platform default (NGN today); each order
// freezes the business's own currency, but the fallback keeps every Money well-formed.
func NewService(repo Repository, pricer Pricer, taxer Taxer, tokens TokenResolver, currency string, log *slog.Logger) *service {
	c := money.Currency(currency)
	if currency == "" {
		c = money.NGN
	}
	return &service{repo: repo, pricer: pricer, taxer: taxer, tokens: tokens, currency: c, log: log}
}

// WithTables wires the table resolver used by the staff order-placement path (composition root).
// Without it, PlaceStaffOrder returns CodeStaffOrderUnavailable rather than placing blind.
func (s *service) WithTables(t TableResolver) *service { s.tables = t; return s }

// WithPrefs wires the business-preferences reader (#30). Without it, orders never auto-accept and use
// the default prep target — placement stays correct, just not preference-driven.
func (s *service) WithPrefs(p PrefsReader) *service { s.prefs = p; return s }

// WithStatus wires the business-status reader (AD2-F1 suspension gate). Without it, placement never
// blocks on suspension here (fail-open) — the money path still enforces suspension regardless.
func (s *service) WithStatus(r StatusReader) *service { s.status = r; return s }

// placementPrefs resolves auto-accept + the target prep minutes for a business, with safe defaults
// when no reader is wired or none are set. A prefs read never fails placement: an error/zero target
// falls back to the default.
func (s *service) placementPrefs(ctx context.Context, businessID uuid.UUID) (autoAccept bool, prepTarget int32) {
	prepTarget = defaultPrepTargetMinutes
	if s.prefs == nil {
		return false, prepTarget
	}
	auto, target := s.prefs.OrderPrefs(ctx, businessID)
	if target > 0 {
		prepTarget = int32(target)
	}
	return auto, prepTarget
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// ============================ PLACE ORDER (guest) ============================

// PlaceOrder is POST /orders/:tableToken (RFC §10, §3d.ii). It is the heart of the module:
//  1. resolve the table token → business/branch/table scope (bad token → 403, never 404);
//  2. price EVERY line server-side against the live menu (the guest never sends a price) — a
//     sold-out or off-menu line fails the whole order with the exact code;
//  3. compute + freeze tax lines for the subtotal in this branch + order context;
//  4. in ONE transaction: insert the order + its snapshotted lines + a kitchen ticket + a per-line
//     tick row, then enqueue order.created on the same tx so SSE fires iff the order commits.
//
// Pay-after is the built path (dine-in default); pay_before is a clean seam for Phase 4.
func (s *service) PlaceOrder(ctx context.Context, token string, req PlaceOrderReq) httpx.ServiceResult[OrderView] {
	scope, ok := s.tokens.Resolve(ctx, strings.TrimSpace(token))
	if !ok {
		return fail[OrderView](CodeBadToken)
	}
	return s.placeInScope(ctx, scope, req)
}

// pendingLine is one priced, snapshotted order line waiting to be inserted.
type pendingLine struct {
	params db.CreateOrderLineParams
}

// priceLines validates and prices every requested line server-side against the live menu (the guest
// never sends a price), returning the rows to insert and the subtotal in minor units. It is the single
// pricing pipeline shared by PlaceOrder/PlaceStaffOrder (which then insert) and QuoteOrder (which does
// not), so a quote can never disagree with what placing the same lines would charge. A failure is
// returned as a typed *httpx.Failure the caller wraps in its own ServiceResult.
func (s *service) priceLines(ctx context.Context, scope GuestScope, lines []PlaceLineReq) ([]pendingLine, int64, *httpx.Failure) {
	branch := scope.BranchID
	pending := make([]pendingLine, 0, len(lines))
	var subtotal int64

	for i, l := range lines {
		if l.Qty < 1 {
			f := httpx.NewFailure(CodeBadQty).WithFields(map[string]string{fmt.Sprintf("lines.%d.qty", i): "must be at least 1"})
			return nil, 0, &f
		}
		// Sane per-line quantity ceiling (N-02): a real kitchen never makes thousands of one line, and
		// a ceiling also keeps the int64 line-total math far from any overflow edge. A guest can't
		// place a multi-billion-naira order any more.
		if l.Qty > maxLineQty {
			f := httpx.NewFailure(CodeBadQty).WithFields(map[string]string{fmt.Sprintf("lines.%d.qty", i): fmt.Sprintf("must be at most %d", maxLineQty)})
			return nil, 0, &f
		}
		if hasControlChars(l.Note) {
			f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{fmt.Sprintf("lines.%d.note", i): "must not contain control characters"})
			return nil, 0, &f
		}
		itemID, err := uuid.Parse(strings.TrimSpace(l.ItemID))
		if err != nil {
			f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{fmt.Sprintf("lines.%d.itemId", i): "invalid"})
			return nil, 0, &f
		}
		var variationID *uuid.UUID
		if l.VariationID != nil && strings.TrimSpace(*l.VariationID) != "" {
			v, err := uuid.Parse(strings.TrimSpace(*l.VariationID))
			if err != nil {
				f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{fmt.Sprintf("lines.%d.variationId", i): "invalid"})
				return nil, 0, &f
			}
			variationID = &v
		}
		sideIDs := make([]uuid.UUID, 0, len(l.SideIDs))
		sideIDStrs := make([]string, 0, len(l.SideIDs))
		for j, sid := range l.SideIDs {
			sv, err := uuid.Parse(strings.TrimSpace(sid))
			if err != nil {
				f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{fmt.Sprintf("lines.%d.sideIds.%d", i, j): "invalid"})
				return nil, 0, &f
			}
			sideIDs = append(sideIDs, sv)
			sideIDStrs = append(sideIDStrs, sv.String())
		}

		priced, err := s.pricer.Price(ctx, scope.BusinessID, &branch, &scope.TableID, itemID, variationID, sideIDs)
		if err != nil {
			f := httpx.NewFailure(CodePersist).WithDiagnostic("price line: " + err.Error())
			return nil, 0, &f
		}
		if !priced.Available {
			switch priced.Reason {
			case "variation":
				f := httpx.NewFailure(CodeVariationBad)
				return nil, 0, &f
			case "side":
				f := httpx.NewFailure(CodeSideBad)
				return nil, 0, &f
			case "item":
				// distinguish "not on this menu" from "sold out": empty name ⇒ unknown item.
				if priced.ItemName == "" {
					f := httpx.NewFailure(CodeItemNotOnMenu)
					return nil, 0, &f
				}
				f := httpx.NewFailure(CodeItemUnavailable)
				return nil, 0, &f
			default:
				f := httpx.NewFailure(CodeItemUnavailable)
				return nil, 0, &f
			}
		}

		lineTotal := priced.UnitPriceMinor * int64(l.Qty)
		subtotal += lineTotal
		pending = append(pending, pendingLine{params: db.CreateOrderLineParams{
			ItemID:                 itemID,
			ItemNameSnapshot:       priced.ItemName,
			VariationID:            optUUID(variationID),
			VariationLabelSnapshot: priced.VariationLabel,
			SideIds:                sideIDStrs,
			SideLabelsSnapshot:     nonNilStrings(priced.SideLabels),
			Qty:                    l.Qty,
			UnitPriceMinor:         priced.UnitPriceMinor,
			LineTotalMinor:         lineTotal,
			Note:                   l.Note,
		}})
	}
	return pending, subtotal, nil
}

// QuoteOrder prices a basket exactly as PlaceOrder would (same pipeline, same tax) without persisting
// anything, so the guest basket/checkout can show Subtotal / Taxes / Total before the order is sent.
func (s *service) QuoteOrder(ctx context.Context, token string, req PlaceOrderReq) httpx.ServiceResult[QuoteView] {
	scope, ok := s.tokens.Resolve(ctx, strings.TrimSpace(token))
	if !ok {
		return fail[QuoteView](CodeBadToken)
	}
	if len(req.Lines) == 0 {
		return fail[QuoteView](CodeEmptyOrder)
	}
	_, subtotal, pf := s.priceLines(ctx, scope, req.Lines)
	if pf != nil {
		return httpx.Err[QuoteView](*pf)
	}
	branch := scope.BranchID
	taxRes, err := s.taxer.Compute(ctx, scope.BusinessID, &branch, subtotal, string(s.currency), "dine_in")
	if err != nil {
		return persist[QuoteView]("compute tax", err)
	}
	return httpx.Ok(QuoteView{
		Subtotal: money.New(subtotal, s.currency),
		TaxTotal: money.New(taxRes.TaxTotalMinor, s.currency),
		Total:    money.New(subtotal+taxRes.TaxTotalMinor, s.currency),
	}, CodeOrderQuote)
}

// placeInScope is the shared placement pipeline for BOTH the guest path (PlaceOrder, scope from a
// table token) and the staff path (PlaceStaffOrder, scope from an authenticated waiter + table id).
// Given a resolved {business, branch, table}, it prices every line server-side against the live menu,
// freezes tax, and in one tx inserts the order + snapshotted lines + kitchen ticket + per-line tick
// rows + the order.created SSE. Keeping it one function is what lets the two entry points share every
// invariant (pricing, sold-out rejection, immutability, one-ticket-per-order) with zero duplication.
func (s *service) placeInScope(ctx context.Context, scope GuestScope, req PlaceOrderReq) httpx.ServiceResult[OrderView] {
	if len(req.Lines) == 0 {
		return fail[OrderView](CodeEmptyOrder)
	}
	// Reject control characters (NUL at minimum) in the order note at the boundary (BUG-09): Postgres
	// text columns can't store U+0000, so an unsanitized NUL reaches pgx and the persist catch-all
	// turns a bad-input into a 500 server-fault. Return a clean validation code instead.
	if hasControlChars(req.Note) {
		return failFields[OrderView](CodeValidation, map[string]string{"note": "must not contain control characters"})
	}

	guestName, nameOK := cleanGuestName(req.GuestName)
	if !nameOK {
		return failFields[OrderView](CodeValidation, map[string]string{"guestName": "must be 1-40 characters with no control characters"})
	}

	if scope.RequireGuestName && (guestName == nil || strings.TrimSpace(*guestName) == "") {
		return failFields[OrderView](CodeValidation, map[string]string{"guestName": "this table asks for your name"})
	}

	guestPhone, phoneOK := cleanGuestPhone(req.GuestPhone)
	if !phoneOK {
		return failFields[OrderView](CodeValidation, map[string]string{"guestPhone": "must be a valid phone number (digits, optional leading +, up to 20 characters)"})
	}

	guestEmail, emailOK := cleanGuestEmail(req.GuestEmail)
	if !emailOK {
		return failFields[OrderView](CodeValidation, map[string]string{"guestEmail": "must be a valid email address"})
	}

	// QA (sprint 022): a paused or inactive table does not take new orders.
	if st, serr := s.repo.TableStatus(ctx, scope.BusinessID, scope.TableID); serr == nil && st != "" && st != "active" {
		return fail[OrderView](CodeTablePaused)
	}
	// Sprint 019 S1: the order's payment mode follows the table's pay_timing ("before" ⇒ prepaid via
	// the existing hosted_url checkout; "after" ⇒ today's dine-in default). A read failure falls back
	// to "after" so placement never breaks on this.
	paymentMode := ModePayAfter
	if pt, err := s.repo.TablePayTiming(ctx, scope.BusinessID, scope.TableID); err == nil && pt == ModePayBefore {
		paymentMode = ModePayBefore
	}

	// AD2-F1 — a suspended (or deleted) business may not take new orders. This runs before any pricing
	// or DB write so a suspended tenant is stopped at the door, on BOTH the guest path (PlaceOrder) and
	// the staff path (PlaceStaffOrder), which share this pipeline. The guest path is unauthenticated, so
	// the money-route suspension middleware (which reads a principal) can't gate it — we resolve the
	// status from scope.BusinessID instead, mirroring the PrefsReader seam.
	//
	// Deliberate fail-OPEN (unlike the money gate, which fails CLOSED): if no status reader is wired, or
	// the read errors, we do NOT block. Rationale — a transient status-read blip must never take down
	// ALL guest ordering for healthy businesses; suspension is still enforced on the money path (where a
	// stale/unreadable status fails closed), so a missed block here only delays enforcement by a request
	// or two and never moves money. Only a successful read of a non-"active" status blocks placement.
	if s.status != nil {
		if st, err := s.status.ActiveStatus(ctx, scope.BusinessID); err == nil && st != "active" {
			return fail[OrderView](codes.BusinessSuspended)
		}
	}

	branch := scope.BranchID
	pending, subtotal, pf := s.priceLines(ctx, scope, req.Lines)
	if pf != nil {
		return httpx.Err[OrderView](*pf)
	}

	// Freeze tax for the subtotal. A dine-in table session is the default context.
	taxRes, err := s.taxer.Compute(ctx, scope.BusinessID, &branch, subtotal, string(s.currency), "dine_in")
	if err != nil {
		return persist[OrderView]("compute tax", err)
	}
	total := subtotal + taxRes.TaxTotalMinor

	// Attach to the table's open session if there is one (batch settle later).
	var sessionID pgtype.UUID
	if sess, found, err := s.repo.GetOpenSessionForTable(ctx, scope.TableID); err == nil && found {
		sessionID = pgtype.UUID{Bytes: sess.ID, Valid: true}
	}

	// #30 — business preferences drive placement: auto-accept skips the 'incoming' hold (the order +
	// its ticket start 'preparing' immediately, no 30s wait), and the target prep minutes come from
	// the owner's "Target prep time" rather than a hardcoded default (also backs the reports card, #16).
	autoAccept, prepTarget := s.placementPrefs(ctx, scope.BusinessID)
	orderStatus := StatusIncoming
	if autoAccept {
		orderStatus = StatusPreparing
	}

	ref := newOrderRef()
	var out OrderView
	txErr := s.repo.Tx(ctx, func(r Repository) error {
		var startedAt *time.Time
		if autoAccept {
			now := time.Now().UTC()
			startedAt = &now
		}
		order, err := r.CreateOrder(ctx, db.CreateOrderParams{
			Ref:                ref,
			BusinessID:         scope.BusinessID,
			BranchID:           branch,
			TableID:            pgtype.UUID{Bytes: scope.TableID, Valid: true},
			SessionID:          sessionID,
			Status:             orderStatus,
			Currency:           string(s.currency),
			SubtotalMinor:      subtotal,
			DiscountMinor:      0,
			ServiceChargeMinor: 0,
			TaxTotalMinor:      taxRes.TaxTotalMinor,
			TotalMinor:         total,
			TaxLines:           taxRes.RawLines,
			PaymentState:       PayUnpaid,
			PaymentMode:        paymentMode,
			PrepTargetMinutes:  prepTarget,
			Note:               req.Note,
			GuestName:          guestName,
			GuestPhone:         guestPhone,
			GuestEmail:         guestEmail,
		})
		if err != nil {
			return err
		}
		// Auto-accept: stamp the order's started_at so the kitchen timer + prep metrics run from now.
		if autoAccept && startedAt != nil {
			if o2, err := r.SetOrderStatus(ctx, db.SetOrderStatusParams{
				Status: StatusPreparing, StartedAt: startedAt, ID: order.ID, BusinessID: scope.BusinessID,
			}); err == nil {
				order = o2
			} else {
				return err
			}
		}

		lines := make([]db.OrderLine, 0, len(pending))
		for _, p := range pending {
			p.params.OrderID = order.ID
			ln, err := r.CreateOrderLine(ctx, p.params)
			if err != nil {
				return err
			}
			lines = append(lines, ln)
		}

		// One kitchen ticket per order (RFC §3d.v), with a per-line tick row.
		ticket, err := r.CreateTicket(ctx, order.ID, scope.BusinessID, branch, nil)
		if err != nil {
			return err
		}
		// Auto-accept: advance the fresh ticket straight to 'preparing' (started), so the kitchen sees
		// an accepted ticket, not one waiting to be tapped in.
		if autoAccept {
			if _, err := r.SetTicketStatus(ctx, scope.BusinessID, ticket.ID, TicketPreparing, true, false); err != nil {
				return err
			}
		}
		for _, ln := range lines {
			if err := r.CreateTicketLineState(ctx, ticket.ID, ln.ID); err != nil {
				return err
			}
		}

		// SSE: light up register + kitchen + guest tracker. Enqueued on the same tx.
		bizID, brID := scope.BusinessID, branch
		if err := r.Enqueue(ctx, EventOrderCreated, &bizID, &brID, orderCreatedPayload{
			OrderID: order.ID.String(), Ref: order.Ref, BranchID: branch.String(),
			TableID: scope.TableID.String(), Status: order.Status,
			TotalMinor: order.TotalMinor, Currency: order.Currency, LineCount: len(lines),
		}); err != nil {
			return err
		}
		out = toOrderView(order, lines)
		return nil
	})
	if txErr != nil {
		return persist[OrderView]("place order", txErr)
	}
	return httpx.Ok(out, CodeOrderPlaced)
}

// ============================ PLACE ORDER (staff "add to order") ============================

// PlaceStaffOrder lets a waiter enter an order on behalf of a table (the FE "Add to order" action).
// Unlike the guest path there is no table token: scope comes from the authenticated staffer's
// business + the branch in the path + the tableId in the body, which must resolve to a real table in
// that business+branch (tenant guard — a foreign/unknown table is CodeTableNotFound, never placed).
//
// Per the approved design: it does NOT mutate an existing order (orders are immutable, one ticket
// each). It creates a NEW order on the table's open session so it batch-settles with the rest of the
// bill, and AUTO-OPENS a session if the table has none (a waiter taking an order implies the table is
// occupied — the floor then shows it immediately). Pay-after only (the waiter is at the table).
func (s *service) PlaceStaffOrder(ctx context.Context, businessID, branchID, tableID uuid.UUID, req PlaceOrderReq) httpx.ServiceResult[OrderView] {
	if s.tables == nil {
		return fail[OrderView](CodeStaffOrderUnavailable)
	}
	// Tenant + branch guard: the table must belong to this business and the named branch.
	tableBranch, ok := s.tables.ResolveTable(ctx, businessID, tableID)
	if !ok {
		return fail[OrderView](CodeTableNotFound)
	}
	if tableBranch != branchID {
		return failFields[OrderView](CodeValidation, map[string]string{"tableId": "not in this branch"})
	}
	// Auto-open the table's session if it has none, so the order attaches and the floor reflects it.
	if _, found, err := s.repo.GetOpenSessionForTable(ctx, tableID); err == nil && !found {
		if _, oerr := s.repo.OpenTableSession(ctx, businessID, branchID, tableID, nil); oerr != nil {
			return persist[OrderView]("auto-open session", oerr)
		}
	}
	return s.placeInScope(ctx, GuestScope{BusinessID: businessID, BranchID: branchID, TableID: tableID}, req)
}

// ============================ TRACK / READ ============================

// TrackOrder is GET /orders/:ref/track (RFC §10) — the guest tracker. Public by ref (the ref is the
// unguessable handle the guest holds); staff-only fields are dropped by the view.
func (s *service) TrackOrder(ctx context.Context, ref string) httpx.ServiceResult[OrderTrackView] {
	o, found, err := s.repo.GetOrderByRef(ctx, strings.TrimSpace(ref))
	if err != nil {
		return persist[OrderTrackView]("get order by ref", err)
	}
	if !found {
		return fail[OrderTrackView](CodeOrderNotFound)
	}
	lines, err := s.repo.ListOrderLines(ctx, o.ID)
	if err != nil {
		return persist[OrderTrackView]("list lines", err)
	}
	return httpx.Ok(toTrackView(o, lines), CodeOrderTrack)
}

// GetOrder is GET /orders/:id (staff, tenant-scoped). Cross-tenant ⇒ 404 via the scoped query —
// but the module's rule is cross-tenant is a not-found to the caller, which is what the scoped
// GetOrder yields (RFC §6 tenant scoping).
func (s *service) GetOrder(ctx context.Context, businessID, orderID uuid.UUID) httpx.ServiceResult[OrderView] {
	o, found, err := s.repo.GetOrder(ctx, businessID, orderID)
	if err != nil {
		return persist[OrderView]("get order", err)
	}
	if !found {
		return fail[OrderView](CodeOrderNotFound)
	}
	lines, err := s.repo.ListOrderLines(ctx, o.ID)
	if err != nil {
		return persist[OrderView]("list lines", err)
	}
	return httpx.Ok(toOrderView(o, lines), CodeOrderDetail)
}

// ListOrders is the register board (GET /branches/:id/orders?status=&from=&to=). Empty status ⇒ all
// live. The optional from/to window (FLAG-24) lets the same endpoint back a dated history view, not
// just the live board; without a window it returns the 200 most-recent orders as before. When a
// window IS given the cap rises to 1000 so a day/week of history isn't silently truncated at 200
// (FLAG-17 — a fuller, cross-branch paginated archive is still a separate future endpoint).
func (s *service) ListOrders(ctx context.Context, businessID, branchID uuid.UUID, status string, from, to *time.Time) httpx.ServiceResult[[]OrderView] {
	var st *string
	if s := strings.TrimSpace(status); s != "" {
		st = &s
	}
	limit := int32(200)
	if from != nil || to != nil {
		limit = 1000
	}
	rows, err := s.repo.ListOrdersForBranch(ctx, businessID, branchID, st, from, to, limit)
	if err != nil {
		return persist[[]OrderView]("list orders", err)
	}
	out := make([]OrderView, 0, len(rows))
	for _, o := range rows {
		lines, err := s.repo.ListOrderLines(ctx, o.ID)
		if err != nil {
			return persist[[]OrderView]("list lines", err)
		}
		out = append(out, toOrderView(o, lines))
	}
	return httpx.Ok(out, CodeOrderList)
}

// archivePageSize caps one page of the owner sales archive; the UI pages with the returned cursor.
const (
	archivePageSize    = 50
	archiveMaxPageSize = 200
)

// ArchiveOrders is the owner-facing, cross-branch, date-filterable, keyset-paginated sales history
// (FLAG-17) — unlike the staff register board it is NOT pinned to one branch and is not capped at
// 200 rows. The cursor is an opaque base64 of the last row's (placedAt, id); pass it back as
// ?cursor= for the next page. A bad cursor is a 422 rather than a silent full-reset.
func (s *service) ArchiveOrders(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, status string, from, to *time.Time, cursor string, limit int32) httpx.ServiceResult[ArchiveView] {
	return s.ArchiveOrdersFiltered(ctx, businessID, ArchiveFilter{BranchID: branchID, Status: status, From: from, To: to}, cursor, limit)
}

// ArchiveOrdersFiltered is ArchiveOrders plus the C-03 sales-history filters (payment state / cancelled,
// amount range, tables, menu items). Unknown state values are a validation failure, not a silent no-op.
func (s *service) ArchiveOrdersFiltered(ctx context.Context, businessID uuid.UUID, f ArchiveFilter, cursor string, limit int32) httpx.ServiceResult[ArchiveView] {
	status := f.Status
	if limit <= 0 {
		limit = archivePageSize
	}
	if limit > archiveMaxPageSize {
		limit = archiveMaxPageSize
	}
	var st *string
	if v := strings.TrimSpace(status); v != "" {
		st = &v
	}
	q, fail := buildArchiveQuery(businessID, f, st)
	if fail != nil {
		return *fail
	}
	q.Limit = limit + 1
	if f.Offset > 0 {
		q.Offset = f.Offset
	}
	if c := strings.TrimSpace(cursor); c != "" {
		at, id, err := decodeArchiveCursor(c)
		if err != nil {
			return failFields[ArchiveView](CodeValidation, map[string]string{"cursor": "invalid"})
		}
		q.CursorPlacedAt, q.CursorID = &at, &id
	}
	rows, err := s.repo.ListOrdersArchive(ctx, q)
	if err != nil {
		return persist[ArchiveView]("archive orders", err)
	}
	// We asked for limit+1 to detect a further page. Trim the sentinel and emit its predecessor's
	// cursor as nextCursor.
	next := ""
	if int32(len(rows)) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next = encodeArchiveCursor(last.PlacedAt, last.ID)
	}
	out := ArchiveView{Orders: make([]ArchiveOrderView, 0, len(rows)), NextCursor: next}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, o := range rows {
		ids = append(ids, o.ID)
	}
	items, methods, err := s.repo.ArchiveEnrichment(ctx, businessID, ids)
	if err != nil {
		return persist[ArchiveView]("archive enrichment", err)
	}
	for _, o := range rows {
		v := toArchiveOrderView(o)
		v.Items, v.PaymentMethod = items[o.ID], methods[o.ID]
		out.Orders = append(out.Orders, v)
	}
	if f.WithTotal {
		n, err := s.repo.CountOrdersArchive(ctx, q)
		if err != nil {
			return persist[ArchiveView]("archive total", err)
		}
		out.Total = &n
	}
	return httpx.Ok(out, CodeOrderList)
}

// buildArchiveQuery validates the filter set into an ArchiveQuery (shared by the list, total and counts paths).
func buildArchiveQuery(businessID uuid.UUID, f ArchiveFilter, st *string) (ArchiveQuery, *httpx.ServiceResult[ArchiveView]) {
	q := ArchiveQuery{BusinessID: businessID, BranchID: f.BranchID, Status: st, From: f.From, To: f.To,
		AmountMin: f.AmountMin, AmountMax: f.AmountMax}
	if v := strings.TrimSpace(f.Search); v != "" {
		q.Search = &v
	}
	bad := func(field, msg string) (ArchiveQuery, *httpx.ServiceResult[ArchiveView]) {
		r := failFields[ArchiveView](CodeValidation, map[string]string{field: msg})
		return q, &r
	}
	for _, state := range f.States {
		switch state {
		case "paid", "unpaid", "partial", "refunded":
			q.PaymentStates = append(q.PaymentStates, state)
		case "cancelled":
			q.WantVoided = true
		default:
			return bad("state", "unknown payment state")
		}
	}
	for _, id := range f.TableIDs {
		if _, err := uuid.Parse(id); err != nil {
			return bad("table", "invalid id")
		}
		q.TableIDs = append(q.TableIDs, id)
	}
	for _, id := range f.ItemIDs {
		if _, err := uuid.Parse(id); err != nil {
			return bad("item", "invalid id")
		}
		q.ItemIDs = append(q.ItemIDs, id)
	}
	return q, nil
}

// ArchiveCounts returns the tab totals (All · Paid · Refunded …) under the active filters, ignoring the
// payment-state filter itself so the tabs stay meaningful whichever one is selected.
func (s *service) ArchiveCounts(ctx context.Context, businessID uuid.UUID, f ArchiveFilter) httpx.ServiceResult[ArchiveCounts] {
	f.States = nil
	var st *string
	if v := strings.TrimSpace(f.Status); v != "" {
		st = &v
	}
	q, fail := buildArchiveQuery(businessID, f, st)
	if fail != nil {
		return failFields[ArchiveCounts](CodeValidation, map[string]string{"filter": "invalid"})
	}
	by, err := s.repo.CountOrdersArchiveByState(ctx, q)
	if err != nil {
		return persist[ArchiveCounts]("archive counts", err)
	}
	c := ArchiveCounts{Paid: by["paid"], Refunded: by["refunded"], Partial: by["partial"], Unpaid: by["unpaid"], Cancelled: by["cancelled"]}
	c.All = c.Paid + c.Refunded + c.Partial + c.Unpaid + c.Cancelled
	return httpx.Ok(c, CodeOrderList)
}

// encodeArchiveCursor / decodeArchiveCursor round-trip the keyset position as an opaque token. The
// format (RFC3339Nano|uuid, base64url) is an implementation detail the client must not parse.
func encodeArchiveCursor(at time.Time, id uuid.UUID) string {
	raw := at.UTC().Format(time.RFC3339Nano) + "|" + id.String()
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeArchiveCursor(s string) (time.Time, uuid.UUID, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	parts := strings.SplitN(string(b), "|", 2)
	if len(parts) != 2 {
		return time.Time{}, uuid.Nil, fmt.Errorf("cursor: malformed")
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	id, err := uuid.Parse(parts[1])
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	return at, id, nil
}

// ============================ LIFECYCLE ============================

// ServeOrder marks a ready order served (RFC §3d.iv). Only ready→served is legal; a voided or
// already-served order is a conflict with the exact code.
func (s *service) ServeOrder(ctx context.Context, businessID, orderID uuid.UUID) httpx.ServiceResult[OrderView] {
	o, found, err := s.repo.GetOrder(ctx, businessID, orderID)
	if err != nil {
		return persist[OrderView]("get order", err)
	}
	if !found {
		return fail[OrderView](CodeOrderNotFound)
	}
	switch o.Status {
	case StatusServed:
		return fail[OrderView](CodeAlreadyServed)
	case StatusVoided:
		return fail[OrderView](CodeAlreadyVoided)
	case StatusReady:
		// ok
	default:
		return fail[OrderView](CodeServeNotReady)
	}
	now := time.Now().UTC()
	updated, err := s.repo.SetOrderStatus(ctx, db.SetOrderStatusParams{
		Status: StatusServed, ServedAt: &now, ID: o.ID, BusinessID: businessID,
	})
	if err != nil {
		return persist[OrderView]("serve order", err)
	}
	s.emitStatus(ctx, updated, "")
	return s.orderViewOf(ctx, updated, CodeOrderServed)
}

// VoidOrder voids a non-terminal order (RFC §3d.iv). Legal from incoming/preparing/ready; a served
// or already-voided order is a conflict.
func (s *service) VoidOrder(ctx context.Context, businessID, orderID uuid.UUID) httpx.ServiceResult[OrderView] {
	o, found, err := s.repo.GetOrder(ctx, businessID, orderID)
	if err != nil {
		return persist[OrderView]("get order", err)
	}
	if !found {
		return fail[OrderView](CodeOrderNotFound)
	}
	switch o.Status {
	case StatusServed:
		return fail[OrderView](CodeAlreadyServed)
	case StatusVoided:
		return fail[OrderView](CodeAlreadyVoided)
	}
	now := time.Now().UTC()
	updated, err := s.repo.SetOrderStatus(ctx, db.SetOrderStatusParams{
		Status: StatusVoided, VoidedAt: &now, ID: o.ID, BusinessID: businessID,
	})
	if err != nil {
		return persist[OrderView]("void order", err)
	}
	s.emitStatus(ctx, updated, "")
	return s.orderViewOf(ctx, updated, CodeOrderVoided)
}

// BumpPrep extends the prep target from the kitchen ("+5 min", RFC §3d.v). addMinutes defaults to 5.
func (s *service) BumpPrep(ctx context.Context, businessID, orderID uuid.UUID, addMinutes int32) httpx.ServiceResult[OrderView] {
	if addMinutes <= 0 {
		addMinutes = 5
	}
	o, found, err := s.repo.GetOrder(ctx, businessID, orderID)
	if err != nil {
		return persist[OrderView]("get order", err)
	}
	if !found {
		return fail[OrderView](CodeOrderNotFound)
	}
	if o.Status == StatusServed || o.Status == StatusVoided {
		return fail[OrderView](CodeBadTransition)
	}
	updated, err := s.repo.BumpPrepTarget(ctx, businessID, orderID, addMinutes)
	if err != nil {
		return persist[OrderView]("bump prep", err)
	}
	s.emitStatus(ctx, updated, "")
	return s.orderViewOf(ctx, updated, CodePrepBumped)
}

// AutoAdvanceDue is the worker tick (RFC §3d.iv): flip every order still incoming past the 30s
// window to preparing, emitting order.status_changed{reason:"auto"} for each. The worker's own tx
// per order keeps a slow SSE emit from blocking the rest. Returns the count advanced.
func (s *service) AutoAdvanceDue(ctx context.Context) (int, error) {
	cands, err := s.repo.AutoAdvanceCandidates(ctx, autoAdvanceAfter)
	if err != nil {
		return 0, err
	}
	n := 0
	now := time.Now().UTC()
	for _, c := range cands {
		err := s.repo.Tx(ctx, func(r Repository) error {
			updated, err := r.SetOrderStatus(ctx, db.SetOrderStatusParams{
				Status: StatusPreparing, StartedAt: &now, ID: c.ID, BusinessID: c.BusinessID,
			})
			if err != nil {
				return err
			}
			bizID, brID := c.BusinessID, c.BranchID
			return r.Enqueue(ctx, EventOrderStatusChanged, &bizID, &brID, orderStatusPayload{
				OrderID: updated.ID.String(), Ref: updated.Ref, BranchID: brID.String(),
				Status: updated.Status, Reason: "auto",
			})
		})
		if err != nil {
			if s.log != nil {
				s.log.Error("order.auto_advance failed", "order", c.ID.String(), "err", err.Error())
			}
			continue
		}
		n++
	}
	return n, nil
}

// LookupForPayment returns the payment-relevant facts about an order (RFC §6b). The payment module
// calls this through a narrow seam to price a charge + guard an already-paid order.
func (s *service) LookupForPayment(ctx context.Context, businessID, orderID uuid.UUID) (PaymentLookup, bool, error) {
	o, found, err := s.repo.GetOrder(ctx, businessID, orderID)
	if err != nil || !found {
		return PaymentLookup{}, found, err
	}
	return PaymentLookup{
		ID: o.ID, BusinessID: o.BusinessID, BranchID: o.BranchID,
		TotalMinor: o.TotalMinor, Currency: o.Currency, PaymentState: o.PaymentState, Status: o.Status,
	}, true, nil
}

// ResolveGuestOrder resolves a guest's (tableToken, order ref) to the payment facts (FLAG-23). The
// guest has no businessID/orderID — only the token and the ref printed on their order. We resolve
// the token to a scope, find the order by ref, and guard that the order belongs to the token's
// business AND table so a guest can only pay an order at their own table (a leaked ref from another
// table, or another business, resolves to not-found, never someone else's bill).
func (s *service) ResolveGuestOrder(ctx context.Context, token, ref string) (PaymentLookup, bool, error) {
	scope, ok := s.tokens.Resolve(ctx, strings.TrimSpace(token))
	if !ok {
		return PaymentLookup{}, false, nil
	}
	o, found, err := s.repo.GetOrderByRef(ctx, strings.TrimSpace(ref))
	if err != nil || !found {
		return PaymentLookup{}, found, err
	}
	// tenant + table guard: the order must be this token's business and table.
	if o.BusinessID != scope.BusinessID {
		return PaymentLookup{}, false, nil
	}
	if !o.TableID.Valid || uuid.UUID(o.TableID.Bytes) != scope.TableID {
		return PaymentLookup{}, false, nil
	}
	return PaymentLookup{
		ID: o.ID, BusinessID: o.BusinessID, BranchID: o.BranchID,
		TotalMinor: o.TotalMinor, Currency: o.Currency, PaymentState: o.PaymentState, Status: o.Status,
	}, true, nil
}

// ============================ KITCHEN TICKETS ============================

// ListTickets is the kitchen display (GET /branches/:id/tickets). The optional status filter controls
// which tickets come back (GAP 5 — a ready ticket was previously unfetchable at the ticket level):
//
//	"" / "active" — the live board: new + preparing, NOT ready (default; unchanged behaviour).
//	"ready"       — only plated/ready tickets (wires the previously-dead ListReadyTicketsForBranch).
//	"all"         — active + ready, so a client can build a full Kanban (new/preparing/ready) in one call.
//
// A ticket leaves the active board once it's marked ready; "ready"/"all" are how the Ready column and
// per-dish prep timing (GAP 6) get the ready rows back.
func (s *service) ListTickets(ctx context.Context, businessID, branchID uuid.UUID, status string) httpx.ServiceResult[[]TicketView] {
	var rows []db.Ticket
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ready":
		r, err := s.repo.ListReadyTicketsForBranch(ctx, businessID, branchID)
		if err != nil {
			return persist[[]TicketView]("list ready tickets", err)
		}
		rows = r
	case "all":
		active, err := s.repo.ListTicketsForBranch(ctx, businessID, branchID)
		if err != nil {
			return persist[[]TicketView]("list tickets", err)
		}
		ready, err := s.repo.ListReadyTicketsForBranch(ctx, businessID, branchID)
		if err != nil {
			return persist[[]TicketView]("list ready tickets", err)
		}
		rows = append(active, ready...)
	default: // "" / "active" / anything else → the live board, unchanged
		r, err := s.repo.ListTicketsForBranch(ctx, businessID, branchID)
		if err != nil {
			return persist[[]TicketView]("list tickets", err)
		}
		rows = r
	}
	out := make([]TicketView, 0, len(rows))
	for _, t := range rows {
		v, err := s.ticketView(ctx, t)
		if err != nil {
			return persist[[]TicketView]("compose ticket", err)
		}
		out = append(out, v)
	}
	return httpx.Ok(out, CodeTicketList)
}

func (s *service) GetTicket(ctx context.Context, businessID, ticketID uuid.UUID) httpx.ServiceResult[TicketView] {
	t, found, err := s.repo.GetTicket(ctx, businessID, ticketID)
	if err != nil {
		return persist[TicketView]("get ticket", err)
	}
	if !found {
		return fail[TicketView](CodeTicketNotFound)
	}
	v, err := s.ticketView(ctx, t)
	if err != nil {
		return persist[TicketView]("compose ticket", err)
	}
	return httpx.Ok(v, CodeTicketDetail)
}

// StartTicket moves new→preparing and advances its order incoming/—→preparing too (the kitchen
// pulling a ticket is the human signal the 30s timer anticipates).
func (s *service) StartTicket(ctx context.Context, businessID, ticketID uuid.UUID) httpx.ServiceResult[TicketView] {
	return s.transitionTicket(ctx, businessID, ticketID, TicketPreparing, CodeTicketStarted)
}

// ReadyTicket moves a ticket →ready and its order →ready (the dish is up).
func (s *service) ReadyTicket(ctx context.Context, businessID, ticketID uuid.UUID) httpx.ServiceResult[TicketView] {
	return s.transitionTicket(ctx, businessID, ticketID, TicketReady, CodeTicketReady)
}

func (s *service) transitionTicket(ctx context.Context, businessID, ticketID uuid.UUID, target string, okCode codes.Code) httpx.ServiceResult[TicketView] {
	t, found, err := s.repo.GetTicket(ctx, businessID, ticketID)
	if err != nil {
		return persist[TicketView]("get ticket", err)
	}
	if !found {
		return fail[TicketView](CodeTicketNotFound)
	}
	// legal: new→preparing→ready, monotone. A backwards move is a conflict.
	if !ticketCanAdvance(t.Status, target) {
		return fail[TicketView](CodeBadTransition)
	}
	var out TicketView
	txErr := s.repo.Tx(ctx, func(r Repository) error {
		updated, err := r.SetTicketStatus(ctx, businessID, ticketID, target, target == TicketPreparing, target == TicketReady)
		if err != nil {
			return err
		}
		// cascade order status
		orderStatus := StatusPreparing
		var readyAt *time.Time
		if target == TicketReady {
			orderStatus = StatusReady
			now := time.Now().UTC()
			readyAt = &now
		}
		o, found, err := r.GetOrder(ctx, businessID, updated.OrderID)
		if err != nil {
			return err
		}
		if found && o.Status != StatusVoided && o.Status != StatusServed {
			now := time.Now().UTC()
			startedAt := &now
			if orderStatus == StatusReady {
				startedAt = nil // COALESCE keeps the original start
			}
			o, err = r.SetOrderStatus(ctx, db.SetOrderStatusParams{
				Status: orderStatus, StartedAt: startedAt, ReadyAt: readyAt, ID: o.ID, BusinessID: businessID,
			})
			if err != nil {
				return err
			}
			bizID, brID := businessID, o.BranchID
			if err := r.Enqueue(ctx, EventOrderStatusChanged, &bizID, &brID, orderStatusPayload{
				OrderID: o.ID.String(), Ref: o.Ref, BranchID: brID.String(), Status: o.Status,
			}); err != nil {
				return err
			}
		}
		bizID, brID := businessID, updated.BranchID
		if err := r.Enqueue(ctx, EventTicketUpdated, &bizID, &brID, ticketPayload{
			TicketID: updated.ID.String(), OrderID: updated.OrderID.String(), OrderRef: o.Ref,
			BranchID: brID.String(), Status: updated.Status,
		}); err != nil {
			return err
		}
		v, err := s.ticketViewTx(ctx, r, updated)
		if err != nil {
			return err
		}
		out = v
		return nil
	})
	if txErr != nil {
		return persist[TicketView]("transition ticket", txErr)
	}
	return httpx.Ok(out, okCode)
}

// SetLineDone ticks/unticks one kitchen line (RFC §3d.v). Emits ticket.updated so the badge counts
// refresh. It does not by itself mark the ticket ready — the kitchen taps Ready for that.
func (s *service) SetLineDone(ctx context.Context, businessID, ticketID, orderLineID uuid.UUID, done bool) httpx.ServiceResult[TicketView] {
	t, found, err := s.repo.GetTicket(ctx, businessID, ticketID)
	if err != nil {
		return persist[TicketView]("get ticket", err)
	}
	if !found {
		return fail[TicketView](CodeTicketNotFound)
	}
	var out TicketView
	txErr := s.repo.Tx(ctx, func(r Repository) error {
		// The line must belong to THIS ticket (QA KW-04): an unknown/foreign line id is a 404, not a silent 200.
		cur, err := s.ticketViewTx(ctx, r, t)
		if err != nil {
			return err
		}
		onTicket := false
		for _, l := range cur.Lines {
			if l.OrderLineID == orderLineID.String() {
				onTicket = true
				break
			}
		}
		if !onTicket {
			return errLineNotOnTicket
		}
		if err := r.SetTicketLineDone(ctx, ticketID, orderLineID, done); err != nil {
			return err
		}
		bizID, brID := businessID, t.BranchID
		if err := r.Enqueue(ctx, EventTicketUpdated, &bizID, &brID, ticketPayload{
			TicketID: t.ID.String(), OrderID: t.OrderID.String(), BranchID: brID.String(), Status: t.Status,
		}); err != nil {
			return err
		}
		v, err := s.ticketViewTx(ctx, r, t)
		if err != nil {
			return err
		}
		out = v
		return nil
	})
	if errors.Is(txErr, errLineNotOnTicket) {
		return fail[TicketView](CodeLineNotFound)
	}
	if txErr != nil {
		return persist[TicketView]("set line done", txErr)
	}
	return httpx.Ok(out, CodeLineDone)
}

// ============================ TABLE SESSIONS ============================

func (s *service) OpenSession(ctx context.Context, businessID, branchID uuid.UUID, req OpenSessionReq) httpx.ServiceResult[SessionView] {
	tableID, err := uuid.Parse(strings.TrimSpace(req.TableID))
	if err != nil {
		return failFields[SessionView](CodeValidation, map[string]string{"tableId": "invalid"})
	}
	if req.SeatedCount != nil && (*req.SeatedCount < 0 || *req.SeatedCount > 500) {
		return failFields[SessionView](CodeValidation, map[string]string{"seatedCount": "must be between 0 and 500"})
	}
	if ok, cerr := s.repo.TableInBranch(ctx, businessID, branchID, tableID); cerr != nil {
		return persist[SessionView]("check table", cerr)
	} else if !ok {
		return failFields[SessionView](CodeValidation, map[string]string{"tableId": "unknown table"})
	}
	// reuse an already-open session for the table rather than stacking a second one.
	if existing, found, err := s.repo.GetOpenSessionForTable(ctx, tableID); err == nil && found {
		return httpx.Ok(toSessionView(existing), CodeSessionOpened)
	}
	sess, err := s.repo.OpenTableSession(ctx, businessID, branchID, tableID, req.SeatedCount)
	if err != nil {
		return persist[SessionView]("open session", err)
	}
	return httpx.Ok(toSessionView(sess), CodeSessionOpened)
}

func (s *service) GetSession(ctx context.Context, businessID, sessionID uuid.UUID) httpx.ServiceResult[SessionView] {
	sess, found, err := s.repo.GetTableSession(ctx, businessID, sessionID)
	if err != nil {
		return persist[SessionView]("get session", err)
	}
	if !found {
		return fail[SessionView](CodeSessionNotFound)
	}
	return httpx.Ok(toSessionView(sess), CodeSessionDetail)
}

func (s *service) CloseSession(ctx context.Context, businessID, sessionID uuid.UUID) httpx.ServiceResult[SessionView] {
	sess, found, err := s.repo.GetTableSession(ctx, businessID, sessionID)
	if err != nil {
		return persist[SessionView]("get session", err)
	}
	if !found {
		return fail[SessionView](CodeSessionNotFound)
	}
	if sess.ClosedAt != nil {
		return fail[SessionView](CodeSessionClosedErr)
	}
	closed, err := s.repo.CloseTableSession(ctx, businessID, sessionID)
	if err != nil {
		return persist[SessionView]("close session", err)
	}
	return httpx.Ok(toSessionView(closed), CodeSessionClosed)
}

// ============================ floor / occupancy (GAP 9) ============================

// Floor is the waiter floor plan (GET /staff/branches/:id/floor): every table with an open session,
// carrying its owner (assigned waiter), guest count, and how many open orders it has. Table labels
// are joined client-side from the staff tables endpoint (GAP 3); the "calling" state is overlaid from
// the calls board the client already consumes — the order module owns occupancy/ownership only.
func (s *service) Floor(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]FloorTableView] {
	sessions, err := s.repo.ListOpenSessionsForBranch(ctx, businessID, branchID)
	if err != nil {
		return persist[[]FloorTableView]("open sessions", err)
	}
	// Count open (not served/voided) orders per table in one branch read.
	orders, err := s.repo.ListOrdersForBranch(ctx, businessID, branchID, nil, nil, nil, 500)
	if err != nil {
		return persist[[]FloorTableView]("branch orders", err)
	}
	openByTable := map[uuid.UUID]int{}
	for _, o := range orders {
		if o.Status == StatusServed || o.Status == StatusVoided || !o.TableID.Valid {
			continue
		}
		openByTable[uuid.UUID(o.TableID.Bytes)]++
	}
	out := make([]FloorTableView, 0, len(sessions))
	for _, sess := range sessions {
		ft := FloorTableView{
			TableID:     sess.TableID.String(),
			SessionID:   sess.ID.String(),
			SeatedCount: sess.SeatedCount,
			OpenedAt:    iso(sess.OpenedAt),
			OpenOrders:  openByTable[sess.TableID],
		}
		if sess.OwnerUserID.Valid {
			id := uuid.UUID(sess.OwnerUserID.Bytes).String()
			ft.OwnerUserID = &id
		}
		out = append(out, ft)
	}
	return httpx.Ok(out, CodeFloor)
}

// OpenSessionsForBusiness is the cross-module occupancy read (see order.Service): one TableOccupancy
// per table with an open session, keyed by table id across every branch, so the table module's owner
// list can mark occupied tables without importing order. Unoccupied tables are simply absent.
func (s *service) OpenSessionsForBusiness(ctx context.Context, businessID uuid.UUID) (map[uuid.UUID]TableOccupancy, error) {
	sessions, err := s.repo.ListOpenSessionsForBusiness(ctx, businessID)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]TableOccupancy, len(sessions))
	for _, sess := range sessions {
		out[sess.TableID] = TableOccupancy{
			SessionID:   sess.ID,
			SeatedCount: sess.SeatedCount,
			OpenedAt:    sess.OpenedAt,
		}
	}
	return out, nil
}

// AssignSession sets (or clears) the waiter who owns a table session — "this is Blessing's table"
// and end-of-shift hand-off both write through here. A nil ownerUserID clears ownership.
func (s *service) AssignSession(ctx context.Context, businessID, sessionID uuid.UUID, ownerUserID *uuid.UUID) httpx.ServiceResult[SessionView] {
	sess, found, err := s.repo.GetTableSession(ctx, businessID, sessionID)
	if err != nil {
		return persist[SessionView]("get session", err)
	}
	if !found {
		return fail[SessionView](CodeSessionNotFound)
	}
	if sess.ClosedAt != nil {
		return fail[SessionView](CodeSessionClosedErr)
	}
	if ownerUserID != nil {
		if ok, cerr := s.repo.UserInBusiness(ctx, businessID, *ownerUserID); cerr != nil {
			return persist[SessionView]("check owner", cerr)
		} else if !ok {
			return failFields[SessionView](CodeValidation, map[string]string{"ownerUserId": "unknown staff member"})
		}
	}
	if err := s.repo.SetSessionOwner(ctx, businessID, sessionID, ownerUserID); err != nil {
		return persist[SessionView]("set owner", err)
	}
	sess, _, _ = s.repo.GetTableSession(ctx, businessID, sessionID)
	return httpx.Ok(toSessionView(sess), CodeSessionUpdated)
}

// SetSeatedCount updates how many guests are at a table (GAP 9 — the seat-a-walk-in flow).
func (s *service) SetSeatedCount(ctx context.Context, businessID, sessionID uuid.UUID, seated *int32) httpx.ServiceResult[SessionView] {
	sess, found, err := s.repo.GetTableSession(ctx, businessID, sessionID)
	if err != nil {
		return persist[SessionView]("get session", err)
	}
	if !found {
		return fail[SessionView](CodeSessionNotFound)
	}
	if sess.ClosedAt != nil {
		return fail[SessionView](CodeSessionClosedErr)
	}
	if seated != nil && (*seated < 0 || *seated > 500) {
		return failFields[SessionView](CodeValidation, map[string]string{"seatedCount": "must be between 0 and 500"})
	}
	if err := s.repo.SetSessionSeatedCount(ctx, businessID, sessionID, seated); err != nil {
		return persist[SessionView]("set seated", err)
	}
	sess, _, _ = s.repo.GetTableSession(ctx, businessID, sessionID)
	return httpx.Ok(toSessionView(sess), CodeSessionUpdated)
}

// ============================ stations (GAP 7) ============================

func (s *service) ListStations(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]StationView] {
	rows, err := s.repo.ListStationsForBranch(ctx, businessID, branchID)
	if err != nil {
		return persist[[]StationView]("list stations", err)
	}
	out := make([]StationView, 0, len(rows))
	for _, st := range rows {
		out = append(out, toStationView(st))
	}
	return httpx.Ok(out, CodeStationList)
}

func (s *service) CreateStation(ctx context.Context, businessID, branchID uuid.UUID, name string, sort int32) httpx.ServiceResult[StationView] {
	name = strings.TrimSpace(name)
	if name == "" {
		return failFields[StationView](CodeValidation, map[string]string{"name": "required"})
	}
	st, err := s.repo.CreateStation(ctx, businessID, branchID, name, sort)
	if err != nil {
		return persist[StationView]("create station", err)
	}
	return httpx.Ok(toStationView(st), CodeStationSaved)
}

func (s *service) UpdateStation(ctx context.Context, businessID, stationID uuid.UUID, name string, sort int32) httpx.ServiceResult[StationView] {
	st, found, err := s.repo.UpdateStation(ctx, businessID, stationID, strings.TrimSpace(name), sort)
	if err != nil {
		return persist[StationView]("update station", err)
	}
	if !found {
		return fail[StationView](CodeStationNotFound)
	}
	return httpx.Ok(toStationView(st), CodeStationUpdated)
}

func (s *service) DeleteStation(ctx context.Context, businessID, stationID uuid.UUID) httpx.ServiceResult[struct{}] {
	if _, found, err := s.repo.GetStation(ctx, businessID, stationID); err != nil {
		return persist[struct{}]("get station", err)
	} else if !found {
		return fail[struct{}](CodeStationNotFound)
	}
	if err := s.repo.DeleteStation(ctx, businessID, stationID); err != nil {
		return persist[struct{}]("delete station", err)
	}
	return httpx.Ok(struct{}{}, CodeStationRemoved)
}

// RouteTicket assigns a ticket to a station (or clears it with a nil stationID). A given stationID is
// validated to exist in this business first, so a bad id is a clean 404, not a silent SET NULL.
func (s *service) RouteTicket(ctx context.Context, businessID, ticketID uuid.UUID, stationID *uuid.UUID) httpx.ServiceResult[TicketView] {
	t, found, err := s.repo.GetTicket(ctx, businessID, ticketID)
	if err != nil {
		return persist[TicketView]("get ticket", err)
	}
	if !found {
		return fail[TicketView](CodeTicketNotFound)
	}
	if stationID != nil {
		if _, ok, serr := s.repo.GetStation(ctx, businessID, *stationID); serr != nil {
			return persist[TicketView]("get station", serr)
		} else if !ok {
			return fail[TicketView](CodeStationNotFound)
		}
	}
	if err := s.repo.SetTicketStation(ctx, businessID, ticketID, stationID); err != nil {
		return persist[TicketView]("route ticket", err)
	}
	v, err := s.ticketView(ctx, t)
	if err != nil {
		return persist[TicketView]("compose ticket", err)
	}
	// reflect the new station in the returned view (ticketView re-reads line states, not the ticket row)
	if stationID != nil {
		sid := stationID.String()
		v.StationID = &sid
	} else {
		v.StationID = nil
	}
	return httpx.Ok(v, CodeTicketRouted)
}

// ============================ helpers ============================

func (s *service) orderViewOf(ctx context.Context, o db.Order, okCode codes.Code) httpx.ServiceResult[OrderView] {
	lines, err := s.repo.ListOrderLines(ctx, o.ID)
	if err != nil {
		return persist[OrderView]("list lines", err)
	}
	return httpx.Ok(toOrderView(o, lines), okCode)
}

func (s *service) emitStatus(ctx context.Context, o db.Order, reason string) {
	// best-effort SSE on a lifecycle change outside a place/transition tx. Enqueue needs a tx, so
	// wrap a tiny one; a failure here must not fail the caller's already-committed status change.
	err := s.repo.Tx(ctx, func(r Repository) error {
		bizID, brID := o.BusinessID, o.BranchID
		return r.Enqueue(ctx, EventOrderStatusChanged, &bizID, &brID, orderStatusPayload{
			OrderID: o.ID.String(), Ref: o.Ref, BranchID: brID.String(), Status: o.Status, Reason: reason,
		})
	})
	if err != nil && s.log != nil {
		s.log.Error("order.emit_status failed", "order", o.ID.String(), "err", err.Error())
	}
}

func (s *service) ticketView(ctx context.Context, t db.Ticket) (TicketView, error) {
	return s.ticketViewTx(ctx, s.repo, t)
}

func (s *service) ticketViewTx(ctx context.Context, r Repository, t db.Ticket) (TicketView, error) {
	o, found, err := r.GetOrder(ctx, t.BusinessID, t.OrderID)
	if err != nil {
		return TicketView{}, err
	}
	if !found {
		return TicketView{}, fmt.Errorf("ticket %s references missing order", t.ID)
	}
	lines, err := r.ListOrderLines(ctx, t.OrderID)
	if err != nil {
		return TicketView{}, err
	}
	states, err := r.ListTicketLineStates(ctx, t.ID)
	if err != nil {
		return TicketView{}, err
	}
	stateMap := make(map[uuid.UUID]db.TicketLineState, len(states))
	for _, st := range states {
		stateMap[st.OrderLineID] = st
	}
	return toTicketView(t, o, lines, stateMap), nil
}

// ticketCanAdvance enforces the monotone new→preparing→ready machine.
func ticketCanAdvance(from, to string) bool {
	rank := map[string]int{TicketNew: 0, TicketPreparing: 1, TicketReady: 2}
	return rank[to] > rank[from]
}

// newOrderRef mints a short, human-readable, unguessable order ref (RFC §3d.i). Collisions are
// astronomically unlikely at a single restaurant's volume; the DB's unique index is the backstop.
func newOrderRef() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no 0/O/1/I
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	out := make([]byte, 6)
	for i := range b {
		out[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return "SV-" + string(out)
}

// hasControlChars reports whether a free-text note contains a disallowed control character (BUG-09).
// NUL (U+0000) in particular cannot be stored in a Postgres text column; rather than let it reach
// pgx and surface as a 500, we reject it at the boundary. Tab/newline/CR are allowed (a guest can
// legitimately type them in a note); every other C0/C1 control and the Unicode NUL is rejected.
func hasControlChars(note *string) bool {
	if note == nil {
		return false
	}
	for _, r := range *note {
		if r == '\t' || r == '\n' || r == '\r' {
			continue
		}
		if r == 0 || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// maxGuestName mirrors the guest app's cap (cleanGuestName there) so the two never disagree.
const maxGuestName = 40

// cleanGuestName trims and collapses whitespace in the optional guest name. A nil or blank name is
// fine (nil, true); a name over maxGuestName runes or with control characters is rejected.
// cleanGuestEmail trims the optional guest email. A nil/blank email is fine (nil, true); a non-empty
// value must look like an email (contain "@" and a dot after it) and be <= 254 chars, else rejected.
func cleanGuestEmail(in *string) (*string, bool) {
	if in == nil {
		return nil, true
	}
	email := strings.TrimSpace(*in)
	if email == "" {
		return nil, true
	}
	if len(email) > 254 {
		return nil, false
	}
	at := strings.IndexByte(email, '@')
	if at <= 0 || at == len(email)-1 || !strings.Contains(email[at:], ".") {
		return nil, false
	}
	return &email, true
}

func cleanGuestName(in *string) (*string, bool) {
	if in == nil {
		return nil, true
	}
	name := strings.Join(strings.Fields(*in), " ")
	if name == "" {
		return nil, true
	}
	if utf8.RuneCountInString(name) > maxGuestName || hasControlChars(&name) {
		return nil, false
	}
	return &name, true
}

// maxGuestPhone caps the stored phone (sprint 019 F3). Generous — covers +234 numbers and any
// reasonable international format.
const maxGuestPhone = 20

// cleanGuestPhone normalises the optional guest phone for stable grouping in the Customers section:
// strip spaces, dashes, dots and brackets; keep the digits and an optional single leading '+'. A nil
// or blank value is fine (nil, true). The goal is a canonical string two identical real numbers share,
// without mangling (we deliberately do NOT rewrite 0-prefix ↔ +234, which is lossy across formats).
func cleanGuestPhone(in *string) (*string, bool) {
	if in == nil {
		return nil, true
	}
	raw := strings.TrimSpace(*in)
	if raw == "" {
		return nil, true
	}
	var b strings.Builder
	for i, r := range raw {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == 0:
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '.' || r == '(' || r == ')':
			// separators dropped
		default:
			return nil, false // any other character is invalid
		}
	}
	phone := b.String()
	// require at least a few digits so "+" alone or junk is rejected
	digits := strings.TrimPrefix(phone, "+")
	if utf8.RuneCountInString(digits) < 4 || utf8.RuneCountInString(phone) > maxGuestPhone {
		return nil, false
	}
	phone = canonicalNGPhone(phone)
	return &phone, true
}

// canonicalNGPhone turns the common ways a Nigerian mobile number is typed (0803 412 7781, 8034127781,
// 2348034127781, +234 803 412 7781) into one form, +2348034127781, so the Customers list groups a guest's
// visits into ONE customer (QA CU-01). Anything that is not clearly a Nigerian mobile is left as typed.
func canonicalNGPhone(p string) string {
	d := strings.TrimPrefix(p, "+")
	for _, r := range d {
		if r < '0' || r > '9' {
			return p
		}
	}
	switch {
	case strings.HasPrefix(p, "+") && strings.HasPrefix(d, "234") && len(d) == 13:
		return "+" + d
	case !strings.HasPrefix(p, "+") && strings.HasPrefix(d, "234") && len(d) == 13:
		return "+" + d
	case !strings.HasPrefix(p, "+") && len(d) == 11 && d[0] == '0':
		return "+234" + d[1:]
	case !strings.HasPrefix(p, "+") && len(d) == 10 && (d[0] == '7' || d[0] == '8' || d[0] == '9'):
		return "+234" + d
	}
	return p
}

// escapeLike makes a typed search term literal inside ILIKE '%' || term || '%' (a "%" or "_" must not act
// as a wildcard; QA FN-15).
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

var errLineNotOnTicket = errors.New("order: line is not on this ticket")

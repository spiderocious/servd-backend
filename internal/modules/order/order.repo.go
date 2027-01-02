package order

import (
	"context"
	"errors"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// pgRepo is the Postgres-backed order repository. Same tx+outbox shape as identity: bound to a tx
// (q on the tx, pool nil, tx live) it can Enqueue in the SAME transaction so an order.created event
// is durable exactly when the order commits (RFC §4h.i).
type pgRepo struct {
	pool *pgxpool.Pool
	q    *db.Queries
	tx   pgx.Tx
}

// NewRepo builds the repo on a connection pool.
func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{pool: pool, q: db.New(pool)} }

// Tx runs fn inside one transaction, passing a tx-bound repo. Commit on nil error, else rollback.
func (r *pgRepo) Tx(ctx context.Context, fn func(Repository) error) error {
	if r.pool == nil {
		return fn(r)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck — rollback after commit is a no-op
	if err := fn(&pgRepo{pool: nil, q: r.q.WithTx(tx), tx: tx}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Enqueue writes an outbox event on the live tx. Outside a tx it is a programming error.
func (r *pgRepo) Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error {
	if r.tx == nil {
		return errors.New("order: Enqueue must be called inside Tx")
	}
	return outbox.Enqueue(ctx, r.tx, kind, businessID, branchID, payload)
}

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

// ---- orders ----

func (r *pgRepo) CreateOrder(ctx context.Context, p db.CreateOrderParams) (db.Order, error) {
	return r.q.CreateOrder(ctx, p)
}

func (r *pgRepo) CreateOrderLine(ctx context.Context, p db.CreateOrderLineParams) (db.OrderLine, error) {
	return r.q.CreateOrderLine(ctx, p)
}

func (r *pgRepo) GetOrder(ctx context.Context, businessID, orderID uuid.UUID) (db.Order, bool, error) {
	o, err := r.q.GetOrder(ctx, db.GetOrderParams{ID: orderID, BusinessID: businessID})
	if isNoRows(err) {
		return db.Order{}, false, nil
	}
	return o, err == nil, err
}

func (r *pgRepo) GetOrderByRef(ctx context.Context, ref string) (db.Order, bool, error) {
	o, err := r.q.GetOrderByRef(ctx, ref)
	if isNoRows(err) {
		return db.Order{}, false, nil
	}
	return o, err == nil, err
}

func (r *pgRepo) ListOrderLines(ctx context.Context, orderID uuid.UUID) ([]db.OrderLine, error) {
	return r.q.ListOrderLines(ctx, orderID)
}

func (r *pgRepo) ListOrdersForBranch(ctx context.Context, businessID, branchID uuid.UUID, status *string, from, to *time.Time, limit int32) ([]db.Order, error) {
	return r.q.ListOrdersForBranch(ctx, db.ListOrdersForBranchParams{
		BusinessID: businessID, BranchID: branchID, Status: status, FromTs: from, ToTs: to, Lim: limit,
	})
}

func (r *pgRepo) ListOrdersArchive(ctx context.Context, q ArchiveQuery) ([]db.Order, error) {
	return r.q.ListOrdersArchive(ctx, db.ListOrdersArchiveParams{
		BusinessID:     q.BusinessID,
		BranchID:       optUUID(q.BranchID),
		Status:         q.Status,
		FromTs:         q.From,
		ToTs:           q.To,
		PaymentStates:  q.PaymentStates,
		WantVoided:     q.WantVoided,
		AmountMin:      q.AmountMin,
		AmountMax:      q.AmountMax,
		TableIds:       q.TableIDs,
		ItemIds:        q.ItemIDs,
		Search:         q.Search,
		CursorPlacedAt: q.CursorPlacedAt,
		CursorID:       optUUID(q.CursorID),
		RowOffset:      offsetArg(q.Offset),
		Lim:            q.Limit,
	})
}

func offsetArg(n int32) *int32 {
	if n <= 0 {
		return nil
	}
	return &n
}

func (r *pgRepo) CountOrdersArchive(ctx context.Context, q ArchiveQuery) (int64, error) {
	return r.q.CountOrdersArchive(ctx, db.CountOrdersArchiveParams{
		BusinessID: q.BusinessID, BranchID: optUUID(q.BranchID), Status: q.Status, FromTs: q.From, ToTs: q.To,
		PaymentStates: q.PaymentStates, WantVoided: q.WantVoided, AmountMin: q.AmountMin, AmountMax: q.AmountMax,
		TableIds: q.TableIDs, ItemIds: q.ItemIDs, Search: q.Search,
	})
}

func (r *pgRepo) CountOrdersArchiveByState(ctx context.Context, q ArchiveQuery) (map[string]int64, error) {
	rows, err := r.q.CountOrdersArchiveByState(ctx, db.CountOrdersArchiveByStateParams{
		BusinessID: q.BusinessID, BranchID: optUUID(q.BranchID), FromTs: q.From, ToTs: q.To,
		AmountMin: q.AmountMin, AmountMax: q.AmountMax, TableIds: q.TableIDs, ItemIds: q.ItemIDs, Search: q.Search,
	})
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, row := range rows {
		out[row.State] = row.N
	}
	return out, nil
}

func (r *pgRepo) ArchiveEnrichment(ctx context.Context, businessID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]int64, map[uuid.UUID]string, error) {
	items := map[uuid.UUID]int64{}
	methods := map[uuid.UUID]string{}
	if len(ids) == 0 {
		return items, methods, nil
	}
	sids := make([]string, len(ids))
	for i, id := range ids {
		sids[i] = id.String()
	}
	lc, err := r.q.ArchiveLineCounts(ctx, sids)
	if err != nil {
		return nil, nil, err
	}
	for _, l := range lc {
		items[l.OrderID] = l.Items
	}
	pm, err := r.q.ArchivePaymentMethods(ctx, db.ArchivePaymentMethodsParams{BusinessID: businessID, OrderIds: sids})
	if err != nil {
		return nil, nil, err
	}
	for _, p := range pm {
		if p.OrderID.Valid {
			methods[uuid.UUID(p.OrderID.Bytes)] = p.Method
		}
	}
	return items, methods, nil
}

func (r *pgRepo) ListOrdersForSession(ctx context.Context, sessionID uuid.UUID) ([]db.Order, error) {
	return r.q.ListOrdersForSession(ctx, pgtype.UUID{Bytes: sessionID, Valid: true})
}

func (r *pgRepo) SetOrderStatus(ctx context.Context, p db.SetOrderStatusParams) (db.Order, error) {
	return r.q.SetOrderStatus(ctx, p)
}

func (r *pgRepo) BumpPrepTarget(ctx context.Context, businessID, orderID uuid.UUID, minutes int32) (db.Order, error) {
	return r.q.BumpPrepTarget(ctx, db.BumpPrepTargetParams{Minutes: minutes, ID: orderID, BusinessID: businessID})
}

func (r *pgRepo) AutoAdvanceCandidates(ctx context.Context, olderThan time.Duration) ([]db.CountAutoAdvanceCandidatesRow, error) {
	return r.q.CountAutoAdvanceCandidates(ctx, int32(olderThan.Seconds()))
}

// ---- tickets ----

func (r *pgRepo) CreateTicket(ctx context.Context, orderID, businessID, branchID uuid.UUID, note *string) (db.Ticket, error) {
	return r.q.CreateTicket(ctx, db.CreateTicketParams{OrderID: orderID, BusinessID: businessID, BranchID: branchID, Note: note})
}

func (r *pgRepo) CreateTicketLineState(ctx context.Context, ticketID, orderLineID uuid.UUID) error {
	return r.q.CreateTicketLineState(ctx, db.CreateTicketLineStateParams{TicketID: ticketID, OrderLineID: orderLineID})
}

func (r *pgRepo) GetTicket(ctx context.Context, businessID, ticketID uuid.UUID) (db.Ticket, bool, error) {
	t, err := r.q.GetTicket(ctx, db.GetTicketParams{ID: ticketID, BusinessID: businessID})
	if isNoRows(err) {
		return db.Ticket{}, false, nil
	}
	return t, err == nil, err
}

func (r *pgRepo) GetTicketByOrder(ctx context.Context, orderID uuid.UUID) (db.Ticket, bool, error) {
	t, err := r.q.GetTicketByOrder(ctx, orderID)
	if isNoRows(err) {
		return db.Ticket{}, false, nil
	}
	return t, err == nil, err
}

func (r *pgRepo) ListTicketsForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.Ticket, error) {
	return r.q.ListTicketsForBranch(ctx, db.ListTicketsForBranchParams{BusinessID: businessID, BranchID: branchID})
}

// ListReadyTicketsForBranch returns only the branch's ready tickets (status = 'ready'). The default
// kitchen board (ListTicketsForBranch) excludes ready tickets by design — a ticket leaves the board
// once it's plated — so this is the one way to fetch a ready ticket back (GAP 5: previously the
// query existed but no route called it, making a ready ticket unfetchable at the ticket level).
func (r *pgRepo) ListReadyTicketsForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.Ticket, error) {
	return r.q.ListReadyTicketsForBranch(ctx, db.ListReadyTicketsForBranchParams{BusinessID: businessID, BranchID: branchID})
}

func (r *pgRepo) SetTicketStatus(ctx context.Context, businessID, ticketID uuid.UUID, status string, started, ready bool) (db.Ticket, error) {
	now := time.Now().UTC()
	p := db.SetTicketStatusParams{Status: status, ID: ticketID, BusinessID: businessID}
	if started {
		p.StartedAt = &now
	}
	if ready {
		p.ReadyAt = &now
	}
	return r.q.SetTicketStatus(ctx, p)
}

func (r *pgRepo) ListTicketLineStates(ctx context.Context, ticketID uuid.UUID) ([]db.TicketLineState, error) {
	return r.q.ListTicketLineStates(ctx, ticketID)
}

func (r *pgRepo) SetTicketLineDone(ctx context.Context, ticketID, orderLineID uuid.UUID, done bool) error {
	return r.q.SetTicketLineDone(ctx, db.SetTicketLineDoneParams{Done: done, TicketID: ticketID, OrderLineID: orderLineID})
}

// ---- table sessions ----

func (r *pgRepo) OpenTableSession(ctx context.Context, businessID, branchID, tableID uuid.UUID, seated *int32) (db.TableSession, error) {
	return r.q.OpenTableSession(ctx, db.OpenTableSessionParams{
		BusinessID: businessID, BranchID: branchID, TableID: tableID, SeatedCount: seated,
	})
}

func (r *pgRepo) GetTableSession(ctx context.Context, businessID, sessionID uuid.UUID) (db.TableSession, bool, error) {
	s, err := r.q.GetTableSession(ctx, db.GetTableSessionParams{ID: sessionID, BusinessID: businessID})
	if isNoRows(err) {
		return db.TableSession{}, false, nil
	}
	return s, err == nil, err
}

func (r *pgRepo) GetOpenSessionForTable(ctx context.Context, tableID uuid.UUID) (db.TableSession, bool, error) {
	s, err := r.q.GetOpenSessionForTable(ctx, tableID)
	if isNoRows(err) {
		return db.TableSession{}, false, nil
	}
	return s, err == nil, err
}

// TablePayTiming returns the table's pay-before/after setting (sprint 019 S1). A missing table or any
// error falls back to "after" so order placement never fails on this read.
func (r *pgRepo) TablePayTiming(ctx context.Context, businessID, tableID uuid.UUID) (string, error) {
	v, err := r.q.GetTablePayTiming(ctx, db.GetTablePayTimingParams{ID: tableID, BusinessID: businessID})
	if err != nil {
		return "after", err
	}
	return v, nil
}

func (r *pgRepo) CloseTableSession(ctx context.Context, businessID, sessionID uuid.UUID) (db.TableSession, error) {
	return r.q.CloseTableSession(ctx, db.CloseTableSessionParams{ID: sessionID, BusinessID: businessID})
}

func (r *pgRepo) ListOpenSessionsForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.TableSession, error) {
	return r.q.ListOpenSessionsForBranch(ctx, db.ListOpenSessionsForBranchParams{BusinessID: businessID, BranchID: branchID})
}

func (r *pgRepo) ListOpenSessionsForBusiness(ctx context.Context, businessID uuid.UUID) ([]db.TableSession, error) {
	return r.q.ListOpenSessionsForBusiness(ctx, businessID)
}

func (r *pgRepo) SetSessionOwner(ctx context.Context, businessID, sessionID uuid.UUID, ownerUserID *uuid.UUID) error {
	var owner pgtype.UUID
	if ownerUserID != nil {
		owner = pgtype.UUID{Bytes: *ownerUserID, Valid: true}
	}
	return r.q.SetSessionOwner(ctx, db.SetSessionOwnerParams{OwnerUserID: owner, ID: sessionID, BusinessID: businessID})
}

func (r *pgRepo) SetSessionSeatedCount(ctx context.Context, businessID, sessionID uuid.UUID, seated *int32) error {
	return r.q.SetSessionSeatedCount(ctx, db.SetSessionSeatedCountParams{SeatedCount: seated, ID: sessionID, BusinessID: businessID})
}

// --- stations (GAP 7) ---

func (r *pgRepo) CreateStation(ctx context.Context, businessID, branchID uuid.UUID, name string, sort int32) (db.Station, error) {
	return r.q.CreateStation(ctx, db.CreateStationParams{BusinessID: businessID, BranchID: branchID, Name: name, SortOrder: sort})
}

func (r *pgRepo) ListStationsForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.Station, error) {
	return r.q.ListStationsForBranch(ctx, db.ListStationsForBranchParams{BusinessID: businessID, BranchID: branchID})
}

func (r *pgRepo) GetStation(ctx context.Context, businessID, stationID uuid.UUID) (db.Station, bool, error) {
	s, err := r.q.GetStation(ctx, db.GetStationParams{ID: stationID, BusinessID: businessID})
	if isNoRows(err) {
		return db.Station{}, false, nil
	}
	return s, err == nil, err
}

func (r *pgRepo) UpdateStation(ctx context.Context, businessID, stationID uuid.UUID, name string, sort int32) (db.Station, bool, error) {
	s, err := r.q.UpdateStation(ctx, db.UpdateStationParams{ID: stationID, BusinessID: businessID, Name: name, SortOrder: sort})
	if isNoRows(err) {
		return db.Station{}, false, nil
	}
	return s, err == nil, err
}

func (r *pgRepo) DeleteStation(ctx context.Context, businessID, stationID uuid.UUID) error {
	return r.q.DeleteStation(ctx, db.DeleteStationParams{ID: stationID, BusinessID: businessID})
}

func (r *pgRepo) SetTicketStation(ctx context.Context, businessID, ticketID uuid.UUID, stationID *uuid.UUID) error {
	var sid pgtype.UUID
	if stationID != nil {
		sid = pgtype.UUID{Bytes: *stationID, Valid: true}
	}
	return r.q.SetTicketStation(ctx, db.SetTicketStationParams{StationID: sid, ID: ticketID, BusinessID: businessID})
}

func (r *pgRepo) TableInBranch(ctx context.Context, businessID, branchID, tableID uuid.UUID) (bool, error) {
	return r.q.TableInBranch(ctx, db.TableInBranchParams{ID: tableID, BusinessID: businessID, BranchID: branchID})
}

func (r *pgRepo) UserInBusiness(ctx context.Context, businessID, userID uuid.UUID) (bool, error) {
	return r.q.UserInBusiness(ctx, db.UserInBusinessParams{ID: userID, BusinessID: businessID})
}

func (r *pgRepo) TableStatus(ctx context.Context, businessID, tableID uuid.UUID) (string, error) {
	st, err := r.q.GetTableStatusForOrder(ctx, db.GetTableStatusForOrderParams{ID: tableID, BusinessID: businessID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return st, err
}

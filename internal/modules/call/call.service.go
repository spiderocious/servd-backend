package call

import (
	"context"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

type service struct {
	repo   Repository
	tokens TokenResolver
	log    *slog.Logger
}

func NewService(repo Repository, tokens TokenResolver, log *slog.Logger) *service {
	return &service{repo: repo, tokens: tokens, log: log}
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

// ============================ guest create ============================

// CreateGuestCall is POST /calls/:tableToken (RFC §10, §3e.i). Resolve the token → scope, enforce
// the 1-call-per-table-per-2-min throttle, create a waiting call with a server estimate, and emit
// call.created so every waiter covering the area is alerted. First-wins accept drops it elsewhere.
func (s *service) CreateGuestCall(ctx context.Context, token string, req CreateCallReq) httpx.ServiceResult[CallGuestView] {
	scope, ok := s.tokens.Resolve(ctx, strings.TrimSpace(token))
	if !ok {
		return fail[CallGuestView](CodeBadToken)
	}
	if req.Note != nil && utf8.RuneCountInString(*req.Note) > 140 {
		return fail[CallGuestView](CodeNoteTooLong)
	}
	// throttle: a guest call for this table within the window blocks another.
	if last, found, err := s.repo.LastGuestCallForTable(ctx, scope.TableID); err == nil && found {
		if time.Since(last.CreatedAt) < guestCallThrottle && (last.Status == StatusWaiting || last.Status == StatusAccepted) {
			return fail[CallGuestView](CodeThrottled)
		}
	}
	var reasonID *uuid.UUID
	if req.ReasonID != nil && strings.TrimSpace(*req.ReasonID) != "" {
		if id, err := uuid.Parse(strings.TrimSpace(*req.ReasonID)); err == nil {
			if ok, verr := s.repo.ReasonVisible(ctx, scope.BusinessID, id); verr != nil || !ok {
				return failFields[CallGuestView](CodeValidation, map[string]string{"reasonId": "unknown reason"})
			}
			reasonID = &id
		} else {
			return failFields[CallGuestView](CodeValidation, map[string]string{"reasonId": "invalid"})
		}
	}

	var out db.Call
	txErr := s.repo.Tx(ctx, func(r Repository) error {
		c, err := r.CreateCall(ctx, db.CreateCallParams{
			BusinessID: scope.BusinessID, BranchID: scope.BranchID,
			TableID: pgtype.UUID{Bytes: scope.TableID, Valid: true}, AreaID: optUUID(scope.AreaID),
			ReasonID: optUUID(reasonID), Note: req.Note, Source: SourceGuest,
			EstimateSeconds: defaultEstimateSeconds,
		})
		if err != nil {
			return err
		}
		out = c
		return s.emit(r, EventCallCreated, c)
	})
	if txErr != nil {
		return persist[CallGuestView]("create guest call", txErr)
	}
	return httpx.Ok(s.guestView(ctx, out), CodeCallCreated)
}

// TrackCall is GET /calls/:id — the guest modal, by the id it holds.
func (s *service) TrackCall(ctx context.Context, id uuid.UUID) httpx.ServiceResult[CallGuestView] {
	c, found, err := s.repo.GetCallPublic(ctx, id)
	if err != nil {
		return persist[CallGuestView]("get call", err)
	}
	if !found {
		return fail[CallGuestView](CodeCallNotFound)
	}
	return httpx.Ok(s.guestView(ctx, c), CodeCallDetail)
}

// CancelGuestCall is POST /calls/:id/cancel — the guest cancels their own waiting call.
func (s *service) CancelGuestCall(ctx context.Context, id uuid.UUID) httpx.ServiceResult[CallGuestView] {
	var out db.Call
	txErr := s.repo.Tx(ctx, func(r Repository) error {
		c, ok, err := r.CancelCallPublic(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			out = db.Call{} // signal not-cancellable
			return nil
		}
		out = c
		return s.emit(r, EventCallCancelled, c)
	})
	if txErr != nil {
		return persist[CallGuestView]("cancel guest call", txErr)
	}
	if out.ID == uuid.Nil {
		// either not found or not in a cancellable state — look up to disambiguate.
		if _, found, _ := s.repo.GetCallPublic(ctx, id); !found {
			return fail[CallGuestView](CodeCallNotFound)
		}
		return fail[CallGuestView](CodeAlreadyClosed)
	}
	return httpx.Ok(s.guestView(ctx, out), CodeCallCancelled)
}

// ============================ kitchen create ============================

// CreateKitchenCall raises an "order is late" call from the kitchen (RFC §10, source=kitchen). No
// 2-min throttle applies. Returns the staff view.
func (s *service) CreateKitchenCall(ctx context.Context, businessID, branchID uuid.UUID, tableID, areaID, linkedOrderID *uuid.UUID, note *string) httpx.ServiceResult[CallView] {
	if note != nil && utf8.RuneCountInString(*note) > 140 {
		return fail[CallView](CodeNoteTooLong)
	}
	var out db.Call
	txErr := s.repo.Tx(ctx, func(r Repository) error {
		c, err := r.CreateCall(ctx, db.CreateCallParams{
			BusinessID: businessID, BranchID: branchID,
			TableID: optUUID(tableID), AreaID: optUUID(areaID),
			Note: note, Source: SourceKitchen, EstimateSeconds: defaultEstimateSeconds,
			LinkedOrderID: optUUID(linkedOrderID),
		})
		if err != nil {
			return err
		}
		out = c
		return s.emit(r, EventCallCreated, c)
	})
	if txErr != nil {
		return persist[CallView]("create kitchen call", txErr)
	}
	return httpx.Ok(s.viewWithReason(ctx, out), CodeCallCreated)
}

// ============================ staff "call for help" ============================

// CreateStaffCall raises a help call from a staffer on the floor (source=staff) — the FE "Call for
// help" action. It lands on the same waiter/manager calls board as guest and kitchen calls (same
// accept/pass/done lifecycle), so no new surface is needed; it is just a call whose source marks it
// as staff-raised. No 2-min throttle (that guards against guest spam, not staff). The table/area are
// optional — a waiter asking for a hand may not be tied to one table.
func (s *service) CreateStaffCall(ctx context.Context, businessID, branchID uuid.UUID, tableID, areaID *uuid.UUID, note *string) httpx.ServiceResult[CallView] {
	if note != nil && utf8.RuneCountInString(*note) > 140 {
		return fail[CallView](CodeNoteTooLong)
	}
	var out db.Call
	txErr := s.repo.Tx(ctx, func(r Repository) error {
		c, err := r.CreateCall(ctx, db.CreateCallParams{
			BusinessID: businessID, BranchID: branchID,
			TableID: optUUID(tableID), AreaID: optUUID(areaID),
			Note: note, Source: SourceStaff, EstimateSeconds: defaultEstimateSeconds,
		})
		if err != nil {
			return err
		}
		out = c
		return s.emit(r, EventCallCreated, c)
	})
	if txErr != nil {
		return persist[CallView]("create staff call", txErr)
	}
	return httpx.Ok(s.viewWithReason(ctx, out), CodeCallCreated)
}

// ============================ staff board ============================

func (s *service) ListCalls(ctx context.Context, businessID, branchID uuid.UUID, viewer uuid.UUID, status string) httpx.ServiceResult[[]CallView] {
	var st *string
	if v := strings.TrimSpace(status); v != "" {
		st = &v
	}
	var v *uuid.UUID
	if viewer != uuid.Nil {
		v = &viewer
	}
	rows, err := s.repo.ListCallsForBranch(ctx, businessID, branchID, st, v, 200)
	if err != nil {
		return persist[[]CallView]("list calls", err)
	}
	out := make([]CallView, 0, len(rows))
	for _, c := range rows {
		out = append(out, s.viewWithReason(ctx, c))
	}
	return httpx.Ok(out, CodeCallList)
}

func (s *service) GetCall(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[CallView] {
	c, found, err := s.repo.GetCall(ctx, businessID, id)
	if err != nil {
		return persist[CallView]("get call", err)
	}
	if !found {
		return fail[CallView](CodeCallNotFound)
	}
	return httpx.Ok(s.viewWithReason(ctx, c), CodeCallDetail)
}

// AcceptCall is first-wins (RFC §8d.ii): the DB update only touches a still-waiting row, so a second
// accept affects 0 rows and is reported as already-taken.
func (s *service) AcceptCall(ctx context.Context, businessID, userID, id uuid.UUID) httpx.ServiceResult[CallView] {
	var out db.Call
	var taken bool
	txErr := s.repo.Tx(ctx, func(r Repository) error {
		c, ok, err := r.AcceptCall(ctx, businessID, id, userID)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		taken = true
		out = c
		return s.emit(r, EventCallAccepted, c)
	})
	if txErr != nil {
		return persist[CallView]("accept call", txErr)
	}
	if !taken {
		// disambiguate: not found vs already taken/closed.
		if _, found, _ := s.repo.GetCall(ctx, businessID, id); !found {
			return fail[CallView](CodeCallNotFound)
		}
		return fail[CallView](CodeAlreadyTaken)
	}
	return httpx.Ok(s.viewWithReason(ctx, out), CodeCallAccepted)
}

// PassCall returns an accepted|waiting call to the pool and records who passed it + why.
func (s *service) PassCall(ctx context.Context, businessID, userID, id uuid.UUID, reason *string) httpx.ServiceResult[CallView] {
	var out db.Call
	var passed bool
	txErr := s.repo.Tx(ctx, func(r Repository) error {
		c, ok, err := r.PassCall(ctx, businessID, id)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		if err := r.RecordPass(ctx, id, userID, reason); err != nil {
			return err
		}
		passed = true
		out = c
		if err := s.emit(r, EventCallPassed, c); err != nil {
			return err
		}
		// A-04: nobody left on shift who hasn't passed it → tell the manager/owner.
		left, err := r.CountShiftStaffNotPassed(ctx, businessID, c.BranchID, c.ID)
		if err != nil {
			return err
		}
		if left == 0 {
			return s.emit(r, EventCallUnattended, c)
		}
		return nil
	})
	if txErr != nil {
		return persist[CallView]("pass call", txErr)
	}
	if !passed {
		if _, found, _ := s.repo.GetCall(ctx, businessID, id); !found {
			return fail[CallView](CodeCallNotFound)
		}
		return fail[CallView](CodeAlreadyClosed)
	}
	return httpx.Ok(s.viewWithReason(ctx, out), CodeCallPassed)
}

// DoneCall marks an accepted call done (RFC §3g.iii: only done counts toward response time).
func (s *service) DoneCall(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[CallView] {
	var out db.Call
	var done bool
	txErr := s.repo.Tx(ctx, func(r Repository) error {
		c, ok, err := r.DoneCall(ctx, businessID, id)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		done = true
		out = c
		return s.emit(r, EventCallDone, c)
	})
	if txErr != nil {
		return persist[CallView]("done call", txErr)
	}
	if !done {
		cur, found, _ := s.repo.GetCall(ctx, businessID, id)
		if !found {
			return fail[CallView](CodeCallNotFound)
		}
		// Distinguish the two conflict shapes (N-01): a call already done/cancelled is
		// already_closed; one still waiting (never accepted) is not_accepted.
		if cur.Status == "done" || cur.Status == "cancelled" {
			return fail[CallView](CodeAlreadyClosed)
		}
		return fail[CallView](CodeNotAccepted)
	}
	return httpx.Ok(s.viewWithReason(ctx, out), CodeCallDone)
}

// CancelCall lets staff cancel a waiting|accepted call.
func (s *service) CancelCall(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[CallView] {
	var out db.Call
	var cancelled bool
	txErr := s.repo.Tx(ctx, func(r Repository) error {
		c, ok, err := r.CancelCall(ctx, businessID, id)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		cancelled = true
		out = c
		return s.emit(r, EventCallCancelled, c)
	})
	if txErr != nil {
		return persist[CallView]("cancel call", txErr)
	}
	if !cancelled {
		if _, found, _ := s.repo.GetCall(ctx, businessID, id); !found {
			return fail[CallView](CodeCallNotFound)
		}
		return fail[CallView](CodeAlreadyClosed)
	}
	return httpx.Ok(s.viewWithReason(ctx, out), CodeCallCancelled)
}

// ============================ helpers ============================

// emit enqueues a call.* SSE event on the live tx. areaId drives waiter routing (RFC §8d.ii).
func (s *service) emit(r Repository, kind string, c db.Call) error {
	biz, br := c.BusinessID, c.BranchID
	p := callPayload{CallID: c.ID.String(), BranchID: c.BranchID.String(), Status: c.Status, Source: c.Source}
	if c.AreaID.Valid {
		p.AreaID = uuid.UUID(c.AreaID.Bytes).String()
	}
	if c.TableID.Valid {
		p.TableID = uuid.UUID(c.TableID.Bytes).String()
	}
	if c.AcceptedBy.Valid {
		p.AcceptedBy = uuid.UUID(c.AcceptedBy.Bytes).String()
	}
	return r.Enqueue(context.Background(), kind, &biz, &br, p)
}

// viewWithReason builds a CallView, resolving the reason label if the call carries a reason.
func (s *service) viewWithReason(ctx context.Context, c db.Call) CallView {
	var label *string
	if c.ReasonID.Valid {
		if l, found, err := s.repo.ReasonLabel(ctx, uuid.UUID(c.ReasonID.Bytes)); err == nil && found {
			label = &l
		}
	}
	return toCallView(c, label)
}

// guestView is toGuestView plus the display strings the guest modal shows (reason, table, waiter).
func (s *service) guestView(ctx context.Context, c db.Call) CallGuestView {
	v := toGuestView(c)
	reason, table, waiter := s.repo.GuestDetails(ctx, c)
	if reason != "" {
		v.ReasonLabel = &reason
	}
	v.TableLabel = table
	v.WaiterName = firstName(waiter)
	return v
}

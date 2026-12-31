package identity

import (
	"context"

	"github.com/google/uuid"

	"servd/backend/internal/cosmos/access"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/platform/httpx"
)

// SeatLimits is the one-way seam to the plan: how many people a plan lets open the Kitchen / Waiter app.
// Implemented by the subscription module (LimitFor); -1 means unlimited.
type SeatLimits interface {
	LimitFor(ctx context.Context, businessID uuid.UUID, key string) (int64, error)
}

// seatKey maps a seat permission (opening an app) to the plan limit it counts against (D22-16).
var seatKey = map[catalogue.Perm]string{
	catalogue.PermAppKitchenOpen: "kitchens",
	catalogue.PermAppWaiterOpen:  "waiters",
}

// prospectiveSet is what a membership WOULD hold with the given roles, extras and removals.
func (s *service) prospectiveSet(ctx context.Context, businessID uuid.UUID, roleIDs []uuid.UUID, extras, removals []string) (access.Set, bool, error) {
	var asg access.Assignment
	owner := false
	for _, id := range roleIDs {
		role, ok, err := s.repo.GetRole(ctx, businessID, id)
		if err != nil {
			return access.Set{}, false, err
		}
		if !ok {
			continue
		}
		if role.Kind == "owner" {
			owner = true
		}
		asg.Roles = append(asg.Roles, toPerms(role.Permissions))
	}
	asg.Extras, asg.Removals = toPerms(extras), toPerms(removals)
	return access.Resolve(asg, access.ResolveOpts{Owner: owner}), owner, nil
}

// checkSeats refuses a change that would give someone a seat the plan has no room for. Only NEW seats are
// checked: people who already hold one keep it when a plan shrinks (D22-10: block new, keep existing). The
// owner never takes a seat (D22-35).
func (s *service) checkSeats(ctx context.Context, businessID, userID uuid.UUID, want access.Set, wantOwner bool) *httpx.Failure {
	if s.seats == nil || wantOwner {
		return nil
	}
	have, _, _ := s.ResolveAccess(ctx, businessID, userID)
	for perm, key := range seatKey {
		if !want.Has(perm) || have.Has(perm) {
			continue
		}
		limit, err := s.seats.LimitFor(ctx, businessID, key)
		if err != nil || limit < 0 {
			continue // unlimited, or the plan could not be read: do not block on a read error
		}
		users, err := s.repo.ListUsers(ctx, businessID)
		if err != nil {
			continue
		}
		count := 0
		for _, u := range users {
			if u.ID == userID {
				continue
			}
			set, owner, rerr := s.ResolveAccess(ctx, businessID, u.ID)
			if rerr == nil && !owner && set.Has(perm) {
				count++
			}
		}
		if d := access.CheckSeat(perm, count, int(limit)); !d.Allowed {
			f := httpx.NewFailure(d.Code)
			return &f
		}
	}
	return nil
}

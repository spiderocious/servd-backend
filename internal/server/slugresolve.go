package server

import (
	"context"
	"strings"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/identity"
	"servd/backend/internal/platform/httpx"

	"github.com/jackc/pgx/v5/pgxpool"
)

// slugAwareIdentity makes a table's custom link (slug, note-2 #42) resolve exactly like a QR token for
// every guest-facing module (menu, order, call). Those modules all resolve a guest's code through
// identity.Service.ResolveTableToken via the seam adapters in server.go; wrapping it HERE — at the
// composition root, where seams are defined — means no module changes and no duplicate resolution logic.
//
// A real QR token always wins; the slug lookup only runs when the code isn't a token.
type slugAwareIdentity struct {
	identity.Service
	q *db.Queries
}

func newSlugAwareIdentity(svc identity.Service, pool *pgxpool.Pool) slugAwareIdentity {
	return slugAwareIdentity{Service: svc, q: db.New(pool)}
}

func (s slugAwareIdentity) ResolveTableToken(ctx context.Context, token string) httpx.ServiceResult[identity.GuestScope] {
	res := s.Service.ResolveTableToken(ctx, token)
	if res.IsOk() {
		return res
	}
	slug := strings.ToLower(strings.TrimSpace(token))
	if slug == "" {
		return res
	}
	row, err := s.q.ResolveTableSlug(ctx, slug)
	if err != nil {
		// Not a slug either (no row) or the lookup failed: keep the original "unknown code" answer, so
		// a guest can never tell a missing slug from a missing token.
		return res
	}
	return httpx.Ok(identity.GuestScope{BusinessID: row.BusinessID, BranchID: row.BranchID, TableID: row.ID, Token: slug}, identity.CodeMe)
}

package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/access"
	"servd/backend/internal/modules/identity"
	"servd/backend/internal/modules/subscription"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
)

// superseded is what the old per-role gates (RequirePerm / RequireOwner) were replaced with: every route
// now declares its own cosmos.Require, so the group-level gate has nothing left to decide. It stays only
// so module Deps that still take a gate keep compiling; it is removed when those fields are.
func superseded(c *gin.Context) { c.Next() }

const standingTTL = 5 * time.Second

type standingRow struct {
	Member   bool   `json:"m"`
	Business bool   `json:"b"`
	Note     string `json:"n"`
}

// installCosmos wires the access engine: who the caller is, their live standing (a person disabled or a
// restaurant suspended is refused on the very next request, D22-7/29 — cached ~5s), and the plan features.
func installCosmos(pool *pgxpool.Pool, rdb *goredis.Client, ru *httpx.ResponseUtil, sub subscription.Service, log *slog.Logger) {
	cosmos.Install(cosmos.Deps{
		Subject: func(c *gin.Context) (cosmos.Subject, bool) {
			p, ok := identity.CurrentPrincipal(c)
			if !ok {
				return cosmos.Subject{}, false
			}
			return cosmos.Subject{UserID: p.UserID, BusinessID: p.BusinessID, Audience: p.Audience, SessionID: p.SessionID, Held: p.Set}, true
		},
		Standing: func(ctx context.Context, s cosmos.Subject) (access.Standing, error) {
			key := "stand:" + s.UserID.String()
			if rdb != nil {
				if v, err := rdb.Get(ctx, key).Result(); err == nil {
					var r standingRow
					if json.Unmarshal([]byte(v), &r) == nil {
						return access.Standing{BusinessActive: r.Business, MembershipActive: r.Member, MembershipNote: r.Note}, nil
					}
				}
			}
			var mStatus, bStatus string
			var note *string
			err := pool.QueryRow(ctx, `SELECT u.status, b.status, u.status_note FROM users u JOIN businesses b ON b.id = u.business_id WHERE u.id = $1 AND u.business_id = $2`,
				uuid.UUID(s.UserID), uuid.UUID(s.BusinessID)).Scan(&mStatus, &bStatus, &note)
			if err != nil {
				return access.Standing{}, err
			}
			r := standingRow{Member: mStatus == "" || mStatus == "active", Business: bStatus == "active"}
			if note != nil {
				r.Note = *note
			}
			if rdb != nil {
				if b, err := json.Marshal(r); err == nil {
					_ = rdb.Set(ctx, key, b, standingTTL).Err()
				}
			}
			return access.Standing{BusinessActive: r.Business, MembershipActive: r.Member, MembershipNote: r.Note}, nil
		},
		Feature: func(ctx context.Context, businessID uuid.UUID, feature string) (bool, error) {
			return sub.FeatureEnabled(ctx, businessID, feature)
		},
		Fail: func(c *gin.Context, code codes.Code, note string) {
			f := httpx.NewFailure(code)
			if note != "" {
				f = f.WithDiagnostic("note: " + note)
			}
			ru.Fail(c, f)
		},
		Log: log,
	})
}

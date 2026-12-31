package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/access"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/cosmos/templates"
	"servd/backend/internal/modules/admin"
	"servd/backend/internal/modules/identity"
	"servd/backend/internal/modules/partner"
	"servd/backend/internal/modules/payment"
	"servd/backend/internal/modules/subscription"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
)

// superseded is what the old per-role gates (RequirePerm / RequireOwner) were replaced with: every route
// now declares its own cosmos.Require, so the group-level gate has nothing left to decide. It stays only
// so module Deps that still take a gate keep compiling; it is removed when those fields are.
func superseded(c *gin.Context) { c.Next() }

// partnerSet is what every referral partner holds: the partner template plus the baseline.
var partnerSet = access.Resolve(access.Assignment{Roles: [][]catalogue.Perm{templates.Partner().Permissions}}, access.ResolveOpts{})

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
				if ap, aok := admin.CurrentAdmin(c); aok { // operator realm: same engine, own token + roles
					return cosmos.Subject{UserID: ap.AdminID, Audience: auth.AudAdmin, Realm: "platform", Held: ap.Set}, true
				}
				if pid, pok := partner.CurrentPartnerID(c); pok { // referral partners: their own realm + role
					return cosmos.Subject{UserID: pid, Audience: auth.AudPartner, Realm: "partner", Held: partnerSet}, true
				}
				return cosmos.Subject{}, false
			}
			return cosmos.Subject{UserID: p.UserID, BusinessID: p.BusinessID, Audience: p.Audience, SessionID: p.SessionID, Held: p.Set}, true
		},
		Standing: func(ctx context.Context, s cosmos.Subject) (access.Standing, error) {
			if s.Realm == "partner" { // partners have no restaurant; their account is checked at sign-in
				return access.ActiveStanding(), nil
			}
			if s.Realm == "platform" { // operators: a deactivated operator is refused on the next request (cached ~5 s)
				key := "stand:op:" + s.UserID.String()
				if rdb != nil {
					if v, err := rdb.Get(ctx, key).Result(); err == nil {
						return access.Standing{BusinessActive: true, MembershipActive: v == "1"}, nil
					}
				}
				var active bool
				if err := pool.QueryRow(ctx, `SELECT active FROM admin_users WHERE id = $1`, uuid.UUID(s.UserID)).Scan(&active); err != nil {
					return access.Standing{}, err
				}
				if rdb != nil {
					v := "0"
					if active {
						v = "1"
					}
					_ = rdb.Set(ctx, key, v, standingTTL).Err()
				}
				return access.Standing{BusinessActive: true, MembershipActive: active}, nil
			}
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
		BranchInTenant: func(ctx context.Context, businessID, branchID uuid.UUID) (bool, error) {
			var ok bool
			err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1 AND business_id = $2)`, branchID, businessID).Scan(&ok)
			return ok, err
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

// realtimeAllow decides which events this subscriber may receive: each family of events needs its own
// realtime permission (orders, calls, payments, payouts, billing, team). Events outside those families
// (menu, business, AI-Snap) go to anyone who holds at least one realtime permission.
func realtimeAllow(c *gin.Context) func(string) bool {
	fam := map[string]catalogue.Perm{
		"order": catalogue.PermRealtimeOrders, "call": catalogue.PermRealtimeCalls, "payment": catalogue.PermRealtimePayments,
		"payout": catalogue.PermRealtimePayouts, "subscription": catalogue.PermRealtimeBilling, "identity": catalogue.PermRealtimeTeam,
	}
	any := func() bool {
		for _, p := range fam {
			if cosmos.Allowed(c, p) {
				return true
			}
		}
		return false
	}
	held := map[string]bool{}
	for prefix, p := range fam {
		held[prefix] = cosmos.Allowed(c, p)
	}
	anyHeld := any()
	return func(event string) bool {
		prefix := event
		if i := strings.IndexByte(event, '.'); i > 0 {
			prefix = event[:i]
		}
		if _, ok := fam[prefix]; ok {
			return held[prefix]
		}
		return anyHeld
	}
}

// refundApprovalPolicy says whether refunds in a business must be requested and then approved by someone
// else: the plan has the refund-approvals feature AND the owner turned on "manager approval for refunds".
// The subscription service is looked up at call time (payment is built before it).
func (s *Server) refundApprovalPolicy(pool *pgxpool.Pool) payment.ApprovalPolicy {
	return func(ctx context.Context, businessID uuid.UUID) bool {
		if s.subSvc == nil {
			return false
		}
		if on, err := s.subSvc.FeatureEnabled(ctx, businessID, "refund_approvals"); err != nil || !on {
			return false
		}
		var raw []byte
		if err := pool.QueryRow(ctx, `SELECT settings FROM business_settings WHERE business_id = $1`, businessID).Scan(&raw); err != nil {
			return false
		}
		var prefs struct {
			On bool `json:"managerApprovalForRefunds"`
		}
		_ = json.Unmarshal(raw, &prefs)
		return prefs.On
	}
}

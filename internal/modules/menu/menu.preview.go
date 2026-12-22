package menu

import (
	"context"
	"strings"
	"time"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// Menu preview (owner → guest storefront). The owner wants to see their menu EXACTLY as a guest would —
// including menus that are still drafts or outside their schedule, which the real guest endpoint
// (rightly) never serves. The guest app lives on another origin and has no owner session, so the owner
// mints a long-lived, signed, READ-ONLY preview token and opens the guest app with it. The token
// authorises reading this payload and nothing else — never ordering, calling or paying.

// previewTTL is how long a preview link stays valid ("previews should stay long" — product decision).
const previewTTL = 30 * 24 * time.Hour

// Preview menu states, schedule-aware (the schedule is applied in the business's local time).
const (
	PreviewLive        = "live"         // live now: guests can see it right now
	PreviewOffSchedule = "off_schedule" // marked live, but outside its schedule window right now
	PreviewDraft       = "draft"        // not live: guests can't see it at all
)

// PreviewLinkReq asks for a preview token. GroupID empty ⇒ preview every menu of the business.
type PreviewLinkReq struct {
	GroupID string `json:"groupId"`
}

// PreviewLinkView is the minted token + when it stops working.
type PreviewLinkView struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
	// GroupID echoes the scope: set for a single-menu link, empty for the all-menus link.
	GroupID string `json:"groupId,omitempty"`
}

// PreviewMenu is one menu of the preview: the group, its schedule-aware state and its guest content.
type PreviewMenu struct {
	MenuGroup  GuestGroup      `json:"menuGroup"`
	Status     string          `json:"status"`
	Schedule   string          `json:"schedule"` // raw JSON array, so the guest app can label it
	Categories []GuestCategory `json:"categories"`
}

// PreviewView is everything the guest preview screen renders. `Preview` is always true — a client that
// reuses storefront components keys "read-only, no ordering" off it.
type PreviewView struct {
	Preview  bool          `json:"preview"`
	Business GuestBusiness `json:"business"`
	Currency string        `json:"currency"`
	Settings GuestSettings `json:"settings"`
	// Single is true for a one-menu link (no switcher); false when the link covers every menu.
	Single bool          `json:"single"`
	Menus  []PreviewMenu `json:"menus"`
}

// PreviewLink mints a preview token for the caller's business (optionally narrowed to one menu).
func (s *service) PreviewLink(ctx context.Context, businessID uuid.UUID, req PreviewLinkReq) httpx.ServiceResult[PreviewLinkView] {
	if s.previewSecret == "" {
		return httpx.Err[PreviewLinkView](httpx.NewFailure(CodePersist).WithDiagnostic("preview secret not configured"))
	}
	claims := auth.PreviewClaims{BusinessID: businessID}
	var gid *uuid.UUID
	if g := strings.TrimSpace(req.GroupID); g != "" {
		id, ok := parseID(g)
		if !ok {
			return failFields[PreviewLinkView](CodeValidation, map[string]string{"groupId": "must be a valid menu id"})
		}
		_, found, err := s.repo.GetGroup(ctx, businessID, id)
		if err != nil {
			return persist[PreviewLinkView]("get group", err)
		}
		if !found {
			return fail[PreviewLinkView](CodeGroupNotFound) // tenant-scoped: a foreign menu is "not found"
		}
		gid = &id
		claims.GroupID = gid
	}
	exp := s.clock().Add(previewTTL)
	view := PreviewLinkView{Token: auth.SignPreview(s.previewSecret, claims, exp), ExpiresAt: exp}
	if gid != nil {
		view.GroupID = gid.String()
	}
	return httpx.Ok(view, CodePreviewLink)
}

// GuestPreview resolves a preview token to the menus it covers, rendered exactly like the guest
// storefront (same builder) plus a schedule-aware status per menu. A bad/expired token is one
// anti-enumeration "forbidden", same as a bad table token.
func (s *service) GuestPreview(ctx context.Context, token string) httpx.ServiceResult[PreviewView] {
	if s.previewSecret == "" {
		return fail[PreviewView](CodeBadToken)
	}
	claims, err := auth.ParsePreview(s.previewSecret, strings.TrimSpace(token), s.clock())
	if err != nil {
		return fail[PreviewView](CodeBadToken)
	}
	biz := claims.BusinessID

	cur := s.currency
	bizName := ""
	settings := GuestSettings{ShowPrepTimes: true, ShowSoldOut: true, TipsEnabled: true, DefaultTipPercent: 10}
	loc := s.bizLocation(ctx, biz)
	if s.biz != nil {
		if n, c, ok := s.biz.NameAndCurrency(ctx, biz); ok {
			bizName = n
			if c != "" {
				cur = money.Currency(c)
			}
		}
		if sp, ss, te, tip, taxInc, ok := s.biz.GuestPrefs(ctx, biz); ok {
			settings = GuestSettings{ShowPrepTimes: sp, ShowSoldOut: ss, TipsEnabled: te, DefaultTipPercent: tip, ShowPricesWithTaxIncluded: taxInc}
		}
	}

	var groups []MenuGroupRow
	if claims.GroupID != nil {
		g, found, err := s.repo.GetGroup(ctx, biz, *claims.GroupID)
		if err != nil {
			return persist[PreviewView]("get group", err)
		}
		if !found {
			return fail[PreviewView](CodeGroupNotFound) // the menu was deleted after the link was made
		}
		groups = []MenuGroupRow{g}
	} else {
		all, err := s.repo.ListGroups(ctx, biz)
		if err != nil {
			return persist[PreviewView]("list groups", err)
		}
		groups = all
	}

	view := PreviewView{
		Preview:  true,
		Business: GuestBusiness{ID: biz.String(), Name: bizName, LogoURL: s.businessLogo(ctx, biz)},
		Currency: string(cur),
		Settings: settings,
		Single:   claims.GroupID != nil,
		Menus:    []PreviewMenu{},
	}
	nowLocal := s.clock().In(loc)
	for _, g := range groups {
		overlay, err := s.overlay(ctx, biz, branchPtr(g.BranchID))
		if err != nil {
			return persist[PreviewView]("availability", err)
		}
		cats, err := s.guestCategories(ctx, g, cur, overlay, settings)
		if err != nil {
			return persist[PreviewView]("guest categories", err)
		}
		if cats == nil {
			cats = []GuestCategory{}
		}
		status := PreviewLive
		switch {
		case !g.Live:
			status = PreviewDraft
		case !shownAt(g.Schedule, nowLocal):
			status = PreviewOffSchedule
		}
		view.Menus = append(view.Menus, PreviewMenu{
			MenuGroup:  GuestGroup{ID: g.ID.String(), Name: g.Name, Color: g.Color},
			Status:     status,
			Schedule:   g.Schedule,
			Categories: cats,
		})
	}
	return httpx.Ok(view, CodeGuestPreview)
}

// branchPtr converts a nullable DB branch id to the optional-uuid shape the overlay lookup takes.
func branchPtr(p pgtype.UUID) *uuid.UUID {
	if !p.Valid {
		return nil
	}
	id := uuid.UUID(p.Bytes)
	return &id
}

// bizLocation is the restaurant's local time zone (schedules are evaluated in it). It defaults to
// Africa/Lagos (UTC+1, no DST) when the business has none or the seam can't supply one.
func (s *service) bizLocation(ctx context.Context, biz uuid.UUID) *time.Location {
	loc := time.FixedZone("WAT", 3600)
	if s.biz == nil {
		return loc
	}
	if tzp, ok := s.biz.(interface {
		Timezone(ctx context.Context, businessID uuid.UUID) (string, bool)
	}); ok {
		if name, ok := tzp.Timezone(ctx, biz); ok {
			if l, err := time.LoadLocation(name); err == nil {
				return l
			}
		}
	}
	return loc
}

// clock is the service's time source (overridable in tests).
func (s *service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

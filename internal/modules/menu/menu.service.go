package menu

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// GuestScope is the subset of identity's table-token resolution the menu module needs. The
// composition root adapts identity.Service.ResolveTableToken to this seam (one-way dependency).
type GuestScope struct {
	BusinessID uuid.UUID
	BranchID   uuid.UUID
	TableID    uuid.UUID
	// RequireGuestName is the table's "ask for the guest's name before ordering" gate (note-2 #42),
	// filled by the token resolver adapter and surfaced on GuestMenuView so the guest app can honour it.
	RequireGuestName bool
	// TableLabel and BranchLocation are best-effort display data for the storefront header (the table
	// chip and the "Bodija, Ibadan" line), filled by the token resolver adapter. Empty when unknown.
	TableLabel  string
	TablePaused bool
	// BusinessSuspended: the restaurant is suspended/deleted — its QR must not open a menu (QA AD-10).
	BusinessSuspended bool
	BranchLocation    string
	// BranchAddress is the branch's street address (welcome card).
	BranchAddress string
}

// TokenResolver resolves a guest's table token to its scope. ok=false means a bad/inactive token.
type TokenResolver interface {
	Resolve(ctx context.Context, token string) (GuestScope, bool)
}

// BusinessInfo gives the menu module the display name + currency for the guest header, and the
// guest-facing behavioural preferences (#30). Adapted from the business module's Service seam.
type BusinessInfo interface {
	NameAndCurrency(ctx context.Context, businessID uuid.UUID) (name string, currency string, ok bool)
	// GuestPrefs returns the preference flags that shape the guest storefront + checkout (#30/#29):
	// whether to show prep times, whether to grey out (vs hide) sold-out dishes, the tipping config,
	// and whether menu prices are shown tax-included (#29). ok=false ⇒ fall back to sensible defaults
	// (show prep, grey out sold-out, tipping on 10%, prices tax-exclusive).
	GuestPrefs(ctx context.Context, businessID uuid.UUID) (showPrep, showSoldOut, tipsEnabled bool, defaultTipPercent int, pricesTaxIncluded bool, ok bool)
}

// service composes the guest menu, drives owner authoring, and is the pricing seam for orders.
type service struct {
	repo     Repository
	tokens   TokenResolver
	biz      BusinessInfo
	currency money.Currency
	// previewSecret signs/verifies menu-preview tokens (see menu.preview.go). Empty ⇒ previews are off.
	previewSecret string
	now           func() time.Time // test clock; nil ⇒ time.Now
	audit         audit.Writer     // optional: bulk actions write ONE audit entry per batch
}

func NewService(repo Repository, tokens TokenResolver, biz BusinessInfo, currency string) *service {
	c := money.Currency(currency)
	if currency == "" {
		c = money.NGN
	}
	return &service{repo: repo, tokens: tokens, biz: biz, currency: c}
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// availabilityKey indexes the overlay by (kind, targetID).
type availKey struct {
	kind string
	id   uuid.UUID
}

// ============================ GUEST READ ============================

// GuestMenuByToken is GET /menu/:tableToken (RFC §10, §3c): resolve the token → scope, pick the
// live menu group for the branch (table-assigned if any), then compose categories/items with the
// variation/side sets and apply the availability overlay (sold-out marks). The currency comes from
// the business so every price is a well-formed Money.
func (s *service) GuestMenuByToken(ctx context.Context, token string) httpx.ServiceResult[GuestMenuView] {
	token = strings.TrimSpace(token)
	if token == "" {
		return fail[GuestMenuView](CodeBadToken)
	}
	scope, ok := s.tokens.Resolve(ctx, token)
	if !ok {
		return fail[GuestMenuView](CodeBadToken)
	}
	if scope.BusinessSuspended {
		return fail[GuestMenuView](CodeRestaurantUnavailable)
	}
	cur := s.currency
	bizName := ""
	// #30 guest preferences: sensible defaults, overridden by the owner's saved settings.
	settings := GuestSettings{ShowPrepTimes: true, ShowSoldOut: true, TipsEnabled: true, DefaultTipPercent: 10}
	if s.biz != nil {
		if n, c, ok := s.biz.NameAndCurrency(ctx, scope.BusinessID); ok {
			bizName = n
			if c != "" {
				cur = money.Currency(c)
			}
		}
		if sp, ss, te, tip, taxInc, ok := s.biz.GuestPrefs(ctx, scope.BusinessID); ok {
			settings = GuestSettings{ShowPrepTimes: sp, ShowSoldOut: ss, TipsEnabled: te, DefaultTipPercent: tip, ShowPricesWithTaxIncluded: taxInc}
		}
	}

	groups, anyLive, err := s.visibleGroups(ctx, scope)
	if err != nil {
		return persist[GuestMenuView]("visible groups", err)
	}

	// availability overlay for this branch scope
	overlay, err := s.overlay(ctx, scope.BusinessID, &scope.BranchID)
	if err != nil {
		return persist[GuestMenuView]("availability", err)
	}

	view := GuestMenuView{
		Business:         GuestBusiness{ID: scope.BusinessID.String(), Name: bizName},
		Currency:         string(cur),
		Settings:         settings,
		RequireGuestName: scope.RequireGuestName,
		Menus:            []GuestMenuEntry{},
	}
	view.Business.Location = scope.BranchLocation
	view.Business.Address = scope.BranchAddress
	view.Business.LogoURL = s.businessLogo(ctx, scope.BusinessID)
	if scope.TableLabel != "" {
		view.Table = &GuestTable{Label: scope.TableLabel, Paused: scope.TablePaused}
	}
	for _, g := range groups {
		cats, err := s.guestCategories(ctx, g, cur, overlay, settings)
		if err != nil {
			return persist[GuestMenuView]("guest categories", err)
		}
		if len(cats) == 0 {
			continue // a menu with no visible dishes is not worth a tab
		}
		view.Menus = append(view.Menus, GuestMenuEntry{
			MenuGroup:  GuestGroup{ID: g.ID.String(), Name: g.Name, Color: g.Color},
			Schedule:   g.Schedule,
			Categories: cats,
		})
	}
	if len(view.Menus) == 0 {
		if anyLive {
			return fail[GuestMenuView](CodeMenuClosed) // live menus exist, none is being served right now
		}
		return fail[GuestMenuView](CodeNoLiveMenu)
	}
	// Legacy single-menu fields mirror the first menu so older clients keep rendering.
	view.MenuGroup = view.Menus[0].MenuGroup
	view.Categories = view.Menus[0].Categories
	return httpx.Ok(view, CodeGuestMenu)
}

// businessLogo returns the business's logo URL when the BusinessInfo seam can supply one (optional,
// asserted so test fakes and older adapters keep working). Nil ⇒ the guest app shows initials.
func (s *service) businessLogo(ctx context.Context, businessID uuid.UUID) *string {
	if lp, ok := s.biz.(interface {
		LogoURL(ctx context.Context, businessID uuid.UUID) *string
	}); ok {
		return lp.LogoURL(ctx, businessID)
	}
	return nil
}

// guestCategories builds a group's guest-facing category list (visible categories → their guest items
// with variations/sides, availability overlaid, preference-driven hiding applied). Shared by the real
// guest menu and the owner preview so both render identically.
func (s *service) guestCategories(ctx context.Context, group MenuGroupRow, cur money.Currency, overlay map[availKey]string, settings GuestSettings) ([]GuestCategory, error) {
	cats, err := s.repo.ListVisibleCategories(ctx, group.ID)
	if err != nil {
		return nil, fmt.Errorf("categories: %w", err)
	}
	items, err := s.repo.ListItemsForGuest(ctx, group.ID)
	if err != nil {
		return nil, fmt.Errorf("items: %w", err)
	}
	variations, err := s.repo.ListVariationsForGroup(ctx, group.ID)
	if err != nil {
		return nil, fmt.Errorf("variations: %w", err)
	}
	sides, err := s.repo.ListSidesForGroup(ctx, group.ID)
	if err != nil {
		return nil, fmt.Errorf("sides: %w", err)
	}
	varsBySet := map[uuid.UUID][]VariationRow{}
	for _, v := range variations {
		varsBySet[v.VariationSetID] = append(varsBySet[v.VariationSetID], v)
	}
	sidesBySet := map[uuid.UUID][]SideRow{}
	for _, sd := range sides {
		sidesBySet[sd.SideSetID] = append(sidesBySet[sd.SideSetID], sd)
	}
	itemsByCat := map[uuid.UUID][]ItemRow{}
	for _, it := range items {
		itemsByCat[it.CategoryID] = append(itemsByCat[it.CategoryID], it)
	}
	var out []GuestCategory
	for _, c := range cats {
		gc := GuestCategory{ID: c.ID.String(), Name: c.Name}
		for _, it := range itemsByCat[c.ID] {
			gi := s.toGuestItem(it, cur, overlay, varsBySet, sidesBySet)
			// #30: when the owner turns OFF "show sold-out dishes", hide them entirely rather than
			// greying them out. When ON, keep them in the list with SoldOut:true (the UI greys them).
			if gi.SoldOut && !settings.ShowSoldOut {
				continue
			}
			// When prep times are hidden, don't leak them to the guest payload at all.
			if !settings.ShowPrepTimes {
				gi.PrepMinutes = nil
			}
			gc.Items = append(gc.Items, gi)
		}
		// show a category even if empty? No — guests shouldn't see empty tabs.
		if len(gc.Items) > 0 {
			out = append(out, gc)
		}
	}
	return out, nil
}

// visibleGroups returns every menu a guest at this table may see RIGHT NOW, in display order: live, inside
// its schedule (evaluated in the restaurant's time zone), and — when the table has menus assigned —
// restricted to those; a table with no assignment sees all of the branch's. `anyLive` reports whether any
// live menu existed before schedule/assignment filtering, so the caller can tell "closed right now" apart
// from "nothing published".
func (s *service) visibleGroups(ctx context.Context, scope GuestScope) (groups []MenuGroupRow, anyLive bool, err error) {
	live, err := s.repo.LiveGroupsForBranch(ctx, scope.BusinessID, &scope.BranchID) // z_order-ordered
	if err != nil {
		return nil, false, err
	}
	assigned, err := s.repo.GroupIDsForTable(ctx, scope.TableID)
	if err != nil {
		return nil, false, err
	}
	assignedSet := map[uuid.UUID]bool{}
	for _, id := range assigned {
		assignedSet[id] = true
	}
	now := s.clock().In(s.bizLocation(ctx, scope.BusinessID))
	for _, g := range live {
		if len(assignedSet) > 0 && !assignedSet[g.ID] {
			continue
		}
		anyLive = true
		if !shownAt(g.Schedule, now) {
			continue
		}
		groups = append(groups, g)
	}
	return groups, anyLive, nil
}

// overlay builds a lookup of the current availability state per target.
func (s *service) overlay(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID) (map[availKey]string, error) {
	rows, err := s.repo.ListAvailability(ctx, businessID, branchID)
	if err != nil {
		return nil, err
	}
	m := map[availKey]string{}
	now := s.clock()
	for _, a := range rows {
		// A "sold out until 6pm" flag that has already lapsed no longer blocks anything (QA KW-14).
		if a.Until != nil && !a.Until.After(now) {
			continue
		}
		m[availKey{a.TargetKind, a.TargetID}] = a.State
	}
	return m, nil
}

func soldOut(state string) bool { return state == "sold_out" || state == "unavailable" }

func (s *service) toGuestItem(it ItemRow, cur money.Currency, overlay map[availKey]string, varsBySet map[uuid.UUID][]VariationRow, sidesBySet map[uuid.UUID][]SideRow) GuestItem {
	gi := GuestItem{
		ID: it.ID.String(), Name: it.Name, Tag: it.Tag, Description: it.Description,
		PhotoURL: it.PhotoUrl, PrepMinutes: it.PrepMinutes, Popular: it.Popular,
		// FLAG-22: initialise to empty, non-nil slices so the wire always carries [] not null when an
		// item has no variations/sides (the common case). A nil Go slice marshals as JSON null, which
		// crashes any client that does item.variations.filter(...) without a null check.
		Variations: []GuestVariation{},
		Sides:      []GuestSide{},
	}
	// item-level sold-out: the definition status OR the 86-board overlay
	if it.Status == "sold_out" || soldOut(overlay[availKey{"item", it.ID}]) {
		gi.SoldOut = true
	}
	// variations
	if it.VariationSetID.Valid {
		setID := uuid.UUID(it.VariationSetID.Bytes)
		var minPrice *int64
		for _, v := range varsBySet[setID] {
			gv := GuestVariation{ID: v.ID.String(), Label: v.Label, SoldOut: soldOut(overlay[availKey{"variation", v.ID}])}
			if v.PriceMinor != nil {
				m := money.New(*v.PriceMinor, cur)
				gv.Price = &m
				if minPrice == nil || *v.PriceMinor < *minPrice {
					mp := *v.PriceMinor
					minPrice = &mp
				}
			}
			gi.Variations = append(gi.Variations, gv)
		}
		if minPrice != nil {
			fp := money.New(*minPrice, cur)
			gi.FromPrice = &fp
		}
	} else if it.BasePriceMinor != nil {
		bp := money.New(*it.BasePriceMinor, cur)
		gi.BasePrice = &bp
	}
	// sides (add-ons)
	if it.SideSetID.Valid {
		setID := uuid.UUID(it.SideSetID.Bytes)
		for _, sd := range sidesBySet[setID] {
			gi.Sides = append(gi.Sides, GuestSide{
				ID: sd.ID.String(), Label: sd.Label, Price: money.New(sd.PriceMinor, cur),
				SoldOut: soldOut(overlay[availKey{"side", sd.ID}]),
			})
		}
	}
	return gi
}

// ============================ PRICING SEAM (for orders) ============================

func (s *service) PriceLine(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, req PriceLineReq) (PricedLine, error) {
	item, found, err := s.repo.GetItem(ctx, businessID, req.ItemID)
	if err != nil {
		return PricedLine{}, err
	}
	if !found {
		return PricedLine{Available: false, Reason: "item"}, nil
	}
	overlay, err := s.overlay(ctx, businessID, branchID)
	if err != nil {
		return PricedLine{}, err
	}
	out := PricedLine{ItemName: item.Name, Available: true}

	// item availability
	if item.Status == "sold_out" || item.Status == "hidden" || soldOut(overlay[availKey{"item", item.ID}]) {
		out.Available = false
		out.Reason = "item"
	}
	// The dish must be on a menu a guest can actually see right now: the menu is live, inside its
	// schedule, and the category is visible. Hiding/unpublishing on the owner side must also stop ordering
	// (QA MN-02/MN-33), not just hide the dish from the list.
	if out.Available {
		live, err := s.repo.LiveGroupsForBranch(ctx, businessID, branchID)
		if err != nil {
			return PricedLine{}, err
		}
		// A table with menus assigned only serves those (same rule as the guest menu, TB-37).
		var assignedSet map[uuid.UUID]bool
		if req.TableID != nil {
			ids, err := s.repo.GroupIDsForTable(ctx, *req.TableID)
			if err != nil {
				return PricedLine{}, err
			}
			if len(ids) > 0 {
				assignedSet = map[uuid.UUID]bool{}
				for _, id := range ids {
					assignedSet[id] = true
				}
			}
		}
		now := s.clock().In(s.bizLocation(ctx, businessID))
		shown := false
		for _, g := range live {
			if assignedSet != nil && !assignedSet[g.ID] {
				continue
			}
			if g.ID == item.MenuGroupID && shownAt(g.Schedule, now) {
				shown = true
				break
			}
		}
		if shown {
			cats, err := s.repo.ListVisibleCategories(ctx, item.MenuGroupID)
			if err != nil {
				return PricedLine{}, err
			}
			shown = false
			for _, c := range cats {
				if c.ID == item.CategoryID {
					shown = true
					break
				}
			}
		}
		if !shown {
			out.Available = false
			out.Reason = "item"
		}
	}

	var unit int64
	if req.VariationID != nil {
		v, ok, err := s.repo.GetVariation(ctx, *req.VariationID)
		if err != nil {
			return PricedLine{}, err
		}
		if !ok || v.PriceMinor == nil || !item.VariationSetID.Valid || uuid.UUID(item.VariationSetID.Bytes) != v.VariationSetID {
			// unknown, not offered, or a size that belongs to a different dish / restaurant
			out.Available = false
			out.Reason = "variation"
		} else {
			unit = *v.PriceMinor
			lbl := v.Label
			out.VariationLabel = &lbl
			if soldOut(overlay[availKey{"variation", v.ID}]) {
				out.Available = false
				out.Reason = "variation"
			}
		}
	} else if item.VariationSetID.Valid && item.BasePriceMinor == nil {
		// a sized dish with no base price: the guest has to pick a size, otherwise it would price at 0
		out.Available = false
		out.Reason = "variation"
	} else if item.BasePriceMinor != nil {
		unit = *item.BasePriceMinor
	}

	seenSide := map[uuid.UUID]bool{}
	for _, sid := range req.SideIDs {
		if seenSide[sid] { // the same add-on twice is one add-on (MN-29); a quantity is the line qty
			continue
		}
		seenSide[sid] = true
		sd, ok, err := s.repo.GetSide(ctx, sid)
		if err != nil {
			return PricedLine{}, err
		}
		if !ok {
			continue
		}
		if !item.SideSetID.Valid || uuid.UUID(item.SideSetID.Bytes) != sd.SideSetID {
			out.Available = false
			out.Reason = "side"
			continue
		}
		if soldOut(overlay[availKey{"side", sd.ID}]) {
			out.Available = false
			out.Reason = "side"
			continue
		}
		unit += sd.PriceMinor
		out.SideLabels = append(out.SideLabels, sd.Label)
	}
	out.UnitPriceMinor = unit
	return out, nil
}

// ============================ OWNER AUTHORING ============================

func (s *service) ListGroups(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]GroupView] {
	rows, err := s.repo.ListGroups(ctx, businessID)
	if err != nil {
		return persist[[]GroupView]("list groups", err)
	}
	out := make([]GroupView, 0, len(rows))
	for _, g := range rows {
		out = append(out, toGroupView(g))
	}
	return httpx.Ok(out, CodeGroups)
}

func (s *service) CreateGroup(ctx context.Context, businessID uuid.UUID, in GroupInput) httpx.ServiceResult[GroupView] {
	if strings.TrimSpace(in.Name) == "" {
		return failFields[GroupView](CodeValidation, map[string]string{"name": "required"})
	}
	var branchID *uuid.UUID
	if in.BranchID != nil && strings.TrimSpace(*in.BranchID) != "" {
		id, ok := parseID(*in.BranchID)
		if !ok {
			return failFields[GroupView](CodeValidation, map[string]string{"branchId": "invalid"})
		}
		if inb, cerr := s.repo.BranchInBusiness(ctx, businessID, id); cerr != nil {
			return persist[GroupView]("check branch", cerr)
		} else if !inb {
			return failFields[GroupView](CodeValidation, map[string]string{"branchId": "unknown branch"})
		}
		branchID = &id
	}
	in.Name = strings.TrimSpace(in.Name)
	row, err := s.repo.CreateGroup(ctx, businessID, branchID, in)
	if err != nil {
		return persist[GroupView]("create group", err)
	}
	return httpx.Ok(toGroupView(row), CodeGroupSaved)
}

func (s *service) UpdateGroup(ctx context.Context, businessID, groupID uuid.UUID, in GroupInput) httpx.ServiceResult[GroupView] {
	cur, found, err := s.repo.GetGroup(ctx, businessID, groupID)
	if err != nil {
		return persist[GroupView]("get group", err)
	}
	if !found {
		return fail[GroupView](CodeGroupNotFound)
	}
	if strings.TrimSpace(in.Name) == "" {
		in.Name = cur.Name
	}
	live := cur.Live
	if in.Live != nil {
		live = *in.Live
	}
	row, err := s.repo.UpdateGroup(ctx, businessID, groupID, in, live)
	if err != nil {
		return persist[GroupView]("update group", err)
	}
	return httpx.Ok(toGroupView(row), CodeGroupUpdated)
}

func (s *service) DeleteGroup(ctx context.Context, businessID, groupID uuid.UUID) httpx.ServiceResult[struct{}] {
	if _, found, err := s.repo.GetGroup(ctx, businessID, groupID); err != nil {
		return persist[struct{}]("get group", err)
	} else if !found {
		return fail[struct{}](CodeGroupNotFound)
	}
	if err := s.repo.DeleteGroup(ctx, businessID, groupID); err != nil {
		return persist[struct{}]("delete group", err)
	}
	return httpx.Ok(struct{}{}, CodeGroupRemoved)
}

func (s *service) requireGroup(ctx context.Context, businessID, groupID uuid.UUID) (MenuGroupRow, *httpx.Failure) {
	g, found, err := s.repo.GetGroup(ctx, businessID, groupID)
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("get group: " + err.Error())
		return MenuGroupRow{}, &f
	}
	if !found {
		f := httpx.NewFailure(CodeGroupNotFound)
		return MenuGroupRow{}, &f
	}
	return g, nil
}

func (s *service) CreateCategory(ctx context.Context, businessID, groupID uuid.UUID, in CategoryInput) httpx.ServiceResult[CategoryView] {
	if f := s.mustGroup(ctx, businessID, groupID); f != nil {
		return httpx.Err[CategoryView](*f)
	}
	if strings.TrimSpace(in.Name) == "" {
		return failFields[CategoryView](CodeValidation, map[string]string{"name": "required"})
	}
	in.Name = strings.TrimSpace(in.Name)
	row, err := s.repo.CreateCategory(ctx, businessID, groupID, in)
	if err != nil {
		return persist[CategoryView]("create category", err)
	}
	return httpx.Ok(toCategoryView(row), CodeCategorySaved)
}

// UpdateCategory renames / hides / reorders an existing category (#23 — the Categories tab could
// create but never edit one, so a typo'd or mis-ordered category was permanent). Tenant-scoped by
// business_id in the query; a category not in this business is a 404, not a server error. The
// category is addressed by its own id (not nested under a group) — its group never changes here.
func (s *service) UpdateCategory(ctx context.Context, businessID, categoryID uuid.UUID, in CategoryInput) httpx.ServiceResult[CategoryView] {
	if strings.TrimSpace(in.Name) == "" {
		return failFields[CategoryView](CodeValidation, map[string]string{"name": "required"})
	}
	in.Name = strings.TrimSpace(in.Name)
	row, found, err := s.repo.UpdateCategory(ctx, businessID, categoryID, in)
	if err != nil {
		return persist[CategoryView]("update category", err)
	}
	if !found {
		return fail[CategoryView](CodeCategoryNotFound)
	}
	return httpx.Ok(toCategoryView(row), CodeCategoryUpdated)
}

// ListCategories returns a group's categories (FLAG-15). Without this a client has no way to resolve
// an item's categoryId back to a name once it leaves the screen that created the category — the
// name is effectively discarded and the category shows as "Uncategorized" everywhere. Mirrors
// ListItems: tenant-scoped via mustGroup, returns the same shape the POST returns per item.
func (s *service) ListCategories(ctx context.Context, businessID, groupID uuid.UUID) httpx.ServiceResult[[]CategoryView] {
	if f := s.mustGroup(ctx, businessID, groupID); f != nil {
		return httpx.Err[[]CategoryView](*f)
	}
	rows, err := s.repo.ListCategories(ctx, groupID)
	if err != nil {
		return persist[[]CategoryView]("list categories", err)
	}
	out := make([]CategoryView, 0, len(rows))
	for _, c := range rows {
		out = append(out, toCategoryView(c))
	}
	return httpx.Ok(out, CodeCategories)
}

// ============================ VARIATION / SIDE SETS (#22) ============================
//
// Variation sets (sizes) and side sets (add-ons) are composed ONCE per menu group and SHARED across
// the items in that group: an item references a set by id via ItemInput.VariationSetID / SideSetID.
// So the owner dish editor creates a set here, gets its id back, and attaches that id when it creates
// or updates an item. A set is reusable — many items may point at the same set. Sets are scoped to a
// menu group (mustGroup tenant-checks the group), and the DB cascades deletes from group → set → rows.

// CreateVariationSet creates a named set of sizes under a menu group, plus its variation rows, and
// returns the whole set (with ids) so the editor can attach it to an item. A set must have at least
// one variation; an empty name or variation label is rejected.
func (s *service) CreateVariationSet(ctx context.Context, businessID, groupID uuid.UUID, in VariationSetInput) httpx.ServiceResult[VariationSetView] {
	if f := s.mustGroup(ctx, businessID, groupID); f != nil {
		return httpx.Err[VariationSetView](*f)
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return failFields[VariationSetView](CodeValidation, map[string]string{"name": "required"})
	}
	if len(in.Variations) == 0 {
		return failFields[VariationSetView](CodeValidation, map[string]string{"variations": "at least one variation is required"})
	}
	for i := range in.Variations {
		in.Variations[i].Label = strings.TrimSpace(in.Variations[i].Label)
		if in.Variations[i].Label == "" {
			return failFields[VariationSetView](CodeValidation, map[string]string{"variations": "every variation needs a label"})
		}
		if in.Variations[i].PriceMinor != nil && *in.Variations[i].PriceMinor < 0 {
			return failFields[VariationSetView](CodeValidation, map[string]string{"variations": "price cannot be negative"})
		}
	}
	set, err := s.repo.CreateVariationSet(ctx, businessID, groupID, in.Name)
	if err != nil {
		return persist[VariationSetView]("create variation set", err)
	}
	rows := make([]VariationRow, 0, len(in.Variations))
	for i, v := range in.Variations {
		if v.SortOrder == 0 {
			v.SortOrder = int32(i)
		}
		row, err := s.repo.CreateVariation(ctx, set.ID, v)
		if err != nil {
			return persist[VariationSetView]("create variation", err)
		}
		rows = append(rows, row)
	}
	return httpx.Ok(toVariationSetView(set, rows, s.currency), CodeAddonSaved)
}

// ListVariationSets returns every variation set in a menu group, each with its variations — the
// Add-ons/Variations tab and the dish editor's "pick a size set" read this.
func (s *service) ListVariationSets(ctx context.Context, businessID, groupID uuid.UUID) httpx.ServiceResult[[]VariationSetView] {
	if f := s.mustGroup(ctx, businessID, groupID); f != nil {
		return httpx.Err[[]VariationSetView](*f)
	}
	sets, err := s.repo.ListVariationSets(ctx, groupID)
	if err != nil {
		return persist[[]VariationSetView]("list variation sets", err)
	}
	out := make([]VariationSetView, 0, len(sets))
	for _, set := range sets {
		rows, err := s.repo.ListVariations(ctx, set.ID)
		if err != nil {
			return persist[[]VariationSetView]("list variations", err)
		}
		out = append(out, toVariationSetView(set, rows, s.currency))
	}
	return httpx.Ok(out, CodeVariationSets)
}

// CreateSideSet creates a named set of add-ons under a menu group, plus its side rows, and returns
// the whole set. At least one side is required; side prices default to 0 (a free add-on is valid).
func (s *service) CreateSideSet(ctx context.Context, businessID, groupID uuid.UUID, in SideSetInput) httpx.ServiceResult[SideSetView] {
	if f := s.mustGroup(ctx, businessID, groupID); f != nil {
		return httpx.Err[SideSetView](*f)
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return failFields[SideSetView](CodeValidation, map[string]string{"name": "required"})
	}
	if len(in.Sides) == 0 {
		return failFields[SideSetView](CodeValidation, map[string]string{"sides": "at least one add-on is required"})
	}
	for i := range in.Sides {
		in.Sides[i].Label = strings.TrimSpace(in.Sides[i].Label)
		if in.Sides[i].Label == "" {
			return failFields[SideSetView](CodeValidation, map[string]string{"sides": "every add-on needs a label"})
		}
		if in.Sides[i].PriceMinor < 0 {
			return failFields[SideSetView](CodeValidation, map[string]string{"sides": "price cannot be negative"})
		}
	}
	set, err := s.repo.CreateSideSet(ctx, businessID, groupID, in.Name)
	if err != nil {
		return persist[SideSetView]("create side set", err)
	}
	rows := make([]SideRow, 0, len(in.Sides))
	for i, sd := range in.Sides {
		if sd.SortOrder == 0 {
			sd.SortOrder = int32(i)
		}
		row, err := s.repo.CreateSide(ctx, set.ID, sd)
		if err != nil {
			return persist[SideSetView]("create side", err)
		}
		rows = append(rows, row)
	}
	return httpx.Ok(toSideSetView(set, rows, s.currency), CodeAddonSaved)
}

// ListSideSets returns every side set in a menu group with its add-ons.
func (s *service) ListSideSets(ctx context.Context, businessID, groupID uuid.UUID) httpx.ServiceResult[[]SideSetView] {
	if f := s.mustGroup(ctx, businessID, groupID); f != nil {
		return httpx.Err[[]SideSetView](*f)
	}
	sets, err := s.repo.ListSideSets(ctx, groupID)
	if err != nil {
		return persist[[]SideSetView]("list side sets", err)
	}
	out := make([]SideSetView, 0, len(sets))
	for _, set := range sets {
		rows, err := s.repo.ListSides(ctx, set.ID)
		if err != nil {
			return persist[[]SideSetView]("list sides", err)
		}
		out = append(out, toSideSetView(set, rows, s.currency))
	}
	return httpx.Ok(out, CodeSideSets)
}

func (s *service) ListItems(ctx context.Context, businessID, groupID uuid.UUID) httpx.ServiceResult[[]ItemView] {
	if f := s.mustGroup(ctx, businessID, groupID); f != nil {
		return httpx.Err[[]ItemView](*f)
	}
	rows, err := s.repo.ListItems(ctx, groupID)
	if err != nil {
		return persist[[]ItemView]("list items", err)
	}
	out := make([]ItemView, 0, len(rows))
	for _, it := range rows {
		out = append(out, toItemView(it, s.currency))
	}
	return httpx.Ok(out, CodeItems)
}

func (s *service) CreateItem(ctx context.Context, businessID, groupID uuid.UUID, in ItemInput) httpx.ServiceResult[ItemView] {
	if f := s.mustGroup(ctx, businessID, groupID); f != nil {
		return httpx.Err[ItemView](*f)
	}
	if f := validateItem(in); f != nil {
		return failFields[ItemView](CodeValidation, f)
	}
	if f := s.checkItemRefs(ctx, businessID, groupID, in); f != nil {
		return httpx.Err[ItemView](*f)
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Status == "" {
		in.Status = "available"
	}
	row, err := s.repo.CreateItem(ctx, businessID, groupID, in)
	if err != nil {
		return persist[ItemView]("create item", err)
	}
	return httpx.Ok(toItemView(row, s.currency), CodeItemSaved)
}

func (s *service) UpdateItem(ctx context.Context, businessID, itemID uuid.UUID, in ItemInput) httpx.ServiceResult[ItemView] {
	if _, found, err := s.repo.GetItem(ctx, businessID, itemID); err != nil {
		return persist[ItemView]("get item", err)
	} else if !found {
		return fail[ItemView](CodeItemNotFound)
	}
	if f := validateItem(in); f != nil {
		return failFields[ItemView](CodeValidation, f)
	}
	cur, _, _ := s.repo.GetItem(ctx, businessID, itemID)
	if f := s.checkItemRefs(ctx, businessID, cur.MenuGroupID, in); f != nil {
		return httpx.Err[ItemView](*f)
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Status == "" {
		in.Status = "available"
	}
	row, err := s.repo.UpdateItem(ctx, businessID, itemID, in)
	if err != nil {
		return persist[ItemView]("update item", err)
	}
	return httpx.Ok(toItemView(row, s.currency), CodeItemUpdated)
}

func (s *service) DeleteItem(ctx context.Context, businessID, itemID uuid.UUID) httpx.ServiceResult[struct{}] {
	if _, found, err := s.repo.GetItem(ctx, businessID, itemID); err != nil {
		return persist[struct{}]("get item", err)
	} else if !found {
		return fail[struct{}](CodeItemNotFound)
	}
	if err := s.repo.DeleteItem(ctx, businessID, itemID); err != nil {
		return persist[struct{}]("delete item", err)
	}
	return httpx.Ok(struct{}{}, CodeItemRemoved)
}

// ============================ KITCHEN 86-BOARD ============================

func (s *service) KitchenBoard(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID) httpx.ServiceResult[[]KitchenBoardItem] {
	overlay, err := s.repo.ListAvailability(ctx, businessID, branchID)
	if err != nil {
		return persist[[]KitchenBoardItem]("availability", err)
	}
	// board shows the overlay rows for items; a full join to all items would need a group — the
	// board is scoped to what's been 86'd plus items in live groups. Here we return the overlay
	// (what the kitchen toggled); the client renders it against its cached menu.
	out := make([]KitchenBoardItem, 0, len(overlay))
	for _, a := range overlay {
		if a.TargetKind != "item" {
			continue
		}
		out = append(out, KitchenBoardItem{ItemID: a.TargetID.String(), State: a.State, Until: a.Until})
	}
	return httpx.Ok(out, CodeKitchenBoard)
}

// KitchenItems (GAP 2) returns the branch's live items — name, group, current availability state,
// and each item's sizes (variations) and add-ons (sides) with their own id + state — so a kitchen
// screen can show named dishes and 86 an individual size/add-on by real id. Sold-out-reachable
// (same gate as the board). The item's effective state is its definition status folded with the
// 86-board overlay; options take their state from the overlay alone (they have no definition status).
func (s *service) KitchenItems(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID) httpx.ServiceResult[[]KitchenItemView] {
	groups, err := s.repo.LiveGroupsForBranch(ctx, businessID, branchID)
	if err != nil {
		return persist[[]KitchenItemView]("live groups", err)
	}
	// overlay keyed by target, carrying state + until so the kitchen can show "sold out until 6pm".
	rows, err := s.repo.ListAvailability(ctx, businessID, branchID)
	if err != nil {
		return persist[[]KitchenItemView]("availability", err)
	}
	type avail struct {
		state string
		until *time.Time
	}
	ov := map[availKey]avail{}
	nowK := s.clock()
	for _, a := range rows {
		if a.Until != nil && !a.Until.After(nowK) { // lapsed "until" = back on the menu
			continue
		}
		ov[availKey{a.TargetKind, a.TargetID}] = avail{a.State, a.Until}
	}
	stateOf := func(kind string, id uuid.UUID, defStatus string) (string, *time.Time) {
		if a, ok := ov[availKey{kind, id}]; ok {
			return a.state, a.until
		}
		if defStatus == "sold_out" || defStatus == "unavailable" {
			return defStatus, nil
		}
		return "available", nil
	}

	out := []KitchenItemView{}
	for _, g := range groups {
		items, err := s.repo.ListItems(ctx, g.ID)
		if err != nil {
			return persist[[]KitchenItemView]("list items", err)
		}
		if len(items) == 0 {
			continue
		}
		// variations/sides are per group; fetch once per group and index by set id.
		vars, err := s.repo.ListVariationsForGroup(ctx, g.ID)
		if err != nil {
			return persist[[]KitchenItemView]("variations", err)
		}
		sides, err := s.repo.ListSidesForGroup(ctx, g.ID)
		if err != nil {
			return persist[[]KitchenItemView]("sides", err)
		}
		varsBySet := map[uuid.UUID][]VariationRow{}
		for _, v := range vars {
			varsBySet[v.VariationSetID] = append(varsBySet[v.VariationSetID], v)
		}
		sidesBySet := map[uuid.UUID][]SideRow{}
		for _, sd := range sides {
			sidesBySet[sd.SideSetID] = append(sidesBySet[sd.SideSetID], sd)
		}

		for _, it := range items {
			state, until := stateOf("item", it.ID, it.Status)
			kv := KitchenItemView{
				ItemID: it.ID.String(), Name: it.Name, GroupID: g.ID.String(), GroupName: g.Name,
				State: state, Until: until,
				Variations: []KitchenOptionView{}, Sides: []KitchenOptionView{},
			}
			if it.VariationSetID.Valid {
				for _, v := range varsBySet[uuid.UUID(it.VariationSetID.Bytes)] {
					st, un := stateOf("variation", v.ID, "")
					kv.Variations = append(kv.Variations, KitchenOptionView{ID: v.ID.String(), Label: v.Label, State: st, Until: un})
				}
			}
			if it.SideSetID.Valid {
				for _, sd := range sidesBySet[uuid.UUID(it.SideSetID.Bytes)] {
					st, un := stateOf("side", sd.ID, "")
					kv.Sides = append(kv.Sides, KitchenOptionView{ID: sd.ID.String(), Label: sd.Label, State: st, Until: un})
				}
			}
			out = append(out, kv)
		}
	}
	return httpx.Ok(out, CodeKitchenItems)
}

func (s *service) SetAvailability(ctx context.Context, businessID uuid.UUID, in AvailabilityInput, setBy *uuid.UUID) httpx.ServiceResult[struct{}] {
	switch in.TargetKind {
	case "item", "variation", "side":
	default:
		return failFields[struct{}](CodeValidation, map[string]string{"targetKind": "must be item, variation or side"})
	}
	switch in.State {
	case "available", "sold_out", "unavailable":
	default:
		return failFields[struct{}](CodeValidation, map[string]string{"state": "must be available, sold_out or unavailable"})
	}
	if _, ok := parseID(in.TargetID); !ok {
		return failFields[struct{}](CodeValidation, map[string]string{"targetId": "required"})
	}
	var branchID *uuid.UUID
	if in.BranchID != nil && strings.TrimSpace(*in.BranchID) != "" {
		if id, ok := parseID(*in.BranchID); ok {
			branchID = &id
		}
	}
	if _, err := s.repo.UpsertAvailability(ctx, businessID, branchID, in, setBy); err != nil {
		return persist[struct{}]("set availability", err)
	}
	return httpx.Ok(struct{}{}, CodeAvailabilitySet)
}

// --- helpers ---

func (s *service) mustGroup(ctx context.Context, businessID, groupID uuid.UUID) *httpx.Failure {
	_, f := s.requireGroup(ctx, businessID, groupID)
	return f
}

// Input limits (QA MN-14/16/19): keep a dish name printable on a ticket, keep line-total math far from
// int64 overflow (price x qty x lines), and keep prep times sane.
const (
	maxItemNameRunes = 120
	maxPriceMinor    = 100_000_000_00 // 100 million major units
	maxPrepMinutes   = 24 * 60
)

func validateItem(in ItemInput) map[string]string {
	f := map[string]string{}
	if strings.TrimSpace(in.Name) == "" {
		f["name"] = "required"
	} else if utf8.RuneCountInString(strings.TrimSpace(in.Name)) > maxItemNameRunes {
		f["name"] = fmt.Sprintf("must be at most %d characters", maxItemNameRunes)
	}
	if in.PrepMinutes != nil && (*in.PrepMinutes < 0 || *in.PrepMinutes > maxPrepMinutes) {
		f["prepMinutes"] = fmt.Sprintf("must be between 0 and %d", maxPrepMinutes)
	}
	if _, ok := parseID(in.CategoryID); !ok {
		f["categoryId"] = "a valid categoryId is required"
	}
	switch in.Status {
	case "", "available", "sold_out", "hidden":
	default:
		f["status"] = "must be available, sold_out or hidden"
	}
	if in.BasePriceMinor != nil && *in.BasePriceMinor < 0 {
		f["price"] = "must not be negative"
	} else if in.BasePriceMinor != nil && *in.BasePriceMinor > maxPriceMinor {
		f["price"] = "is too large"
	}
	// an item needs either a base price or a variation set
	if in.BasePriceMinor == nil && (in.VariationSetID == nil || strings.TrimSpace(*in.VariationSetID) == "") {
		f["price"] = "provide a base price or a variation set"
	}
	if len(f) == 0 {
		return nil
	}
	return f
}

var _ Service = (*service)(nil)

// checkItemRefs refuses an item whose category / variation set / side set is not in this restaurant's menu
// group (QA, sprint 022: a foreign category id used to be accepted and wrote into another restaurant's menu).
func (s *service) checkItemRefs(ctx context.Context, businessID, groupID uuid.UUID, in ItemInput) *httpx.Failure {
	ok, err := s.repo.ItemRefsOK(ctx, businessID, groupID, in)
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("item refs: " + err.Error())
		return &f
	}
	if !ok {
		f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{"categoryId": "must be a category of this menu"})
		return &f
	}
	return nil
}

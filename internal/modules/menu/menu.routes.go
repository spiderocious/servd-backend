package menu

import (
	"context"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/platform/audit"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root. The guest read is public (rate-limited); owner
// authoring needs auth + edit-menus; the kitchen board needs auth + sold-out. The resolver +
// business-info seams + the principal accessor keep this module from importing identity/business.
type Deps struct {
	Pool           *pgxpool.Pool
	RU             *httpx.ResponseUtil
	Currency       string
	Tokens         TokenResolver
	Business       BusinessInfo
	Principal      PrincipalFunc
	Auth           gin.HandlerFunc
	RequireEdit    gin.HandlerFunc // edit-menus
	RequireSoldOut gin.HandlerFunc // sold-out
	GuestLimiter   gin.HandlerFunc // per-IP rate limit for the public guest read
	// PreviewSecret signs menu-preview tokens (the server passes its JWT secret; the module derives a
	// purpose-separated key). Empty ⇒ preview links are disabled.
	PreviewSecret string
	// Audit is optional: one audit entry per bulk action (dishes / menus).
	Audit audit.Writer
}

// Module is the assembled menu feature. Its Service is the pricing seam the order module uses.
type Module struct {
	Service        Service
	controller     *controller
	repo           Repository
	auth           gin.HandlerFunc
	requireEdit    gin.HandlerFunc
	requireSoldOut gin.HandlerFunc
	guestLimiter   gin.HandlerFunc
}

func New(d Deps) *Module {
	repo := NewRepo(d.Pool)
	svc := NewService(repo, d.Tokens, d.Business, d.Currency)
	svc.previewSecret = d.PreviewSecret
	if d.Audit != nil {
		svc = svc.WithAudit(d.Audit)
	}
	return &Module{
		Service:        svc,
		controller:     newController(svc, d.RU, d.Principal),
		repo:           repo,
		auth:           d.Auth,
		requireEdit:    d.RequireEdit,
		requireSoldOut: d.RequireSoldOut,
		guestLimiter:   d.GuestLimiter,
	}
}

// Authoring exposes the menu's create seams to the composition root so another module (AI-Snap) can
// publish items through the menu module rather than writing menu tables directly. It is the concrete
// service, which already owns these methods; returning the interface keeps callers off the struct.
func (m *Module) Authoring() Authoring { return m.controller.svc }

// Authoring is the create-side surface used by the AI-Snap publisher adapter.
type Authoring interface {
	CreateGroup(ctx context.Context, businessID uuid.UUID, in GroupInput) httpx.ServiceResult[GroupView]
	CreateCategory(ctx context.Context, businessID, groupID uuid.UUID, in CategoryInput) httpx.ServiceResult[CategoryView]
	CreateItem(ctx context.Context, businessID, groupID uuid.UUID, in ItemInput) httpx.ServiceResult[ItemView]
}

func (m *Module) Init(ctx context.Context) error {
	return messages.MustHave(requiredMessageKeys()...)
}

// Register mounts the menu routes (RFC §10 guest + §10g owner + §10 kitchen).
func (m *Module) Register(r *gin.RouterGroup) {
	// guest read — public, rate-limited, token in path
	guest := r.Group("/menu")
	if m.guestLimiter != nil {
		guest.Use(m.guestLimiter)
	}
	guest.GET("/:tableToken", cosmos.Capability("table-token"), m.controller.guestMenu)

	// owner preview: the PUBLIC read (the signed token is the credential; read-only) …
	preview := r.Group("/menu-preview")
	if m.guestLimiter != nil {
		preview.Use(m.guestLimiter)
	}
	preview.GET("/:token", cosmos.Capability("preview-token"), m.controller.guestPreview)
	// … and the AUTHED mint (owner + edit-menus), on its own path so it can't collide with /:id routes.
	previewLinks := r.Group("/owner/menu-preview-links")
	previewLinks.Use(m.auth, m.requireEdit)
	previewLinks.POST("", cosmos.Require(catalogue.PermMenuPreviewCreateLink), m.controller.createPreviewLink)

	// owner authoring — auth + edit-menus
	owner := r.Group("/owner/menu-groups")
	owner.Use(m.auth, m.requireEdit)
	{
		owner.GET("", cosmos.Require(catalogue.PermMenuGroupsList), m.controller.listGroups)
		owner.POST("", cosmos.Require(catalogue.PermMenuGroupsCreate), m.controller.createGroup)
		owner.PATCH("/:id", cosmos.RequireAny(catalogue.PermMenuGroupsPublish, catalogue.PermMenuGroupsRename, catalogue.PermMenuGroupsSchedule), m.controller.updateGroup)
		owner.DELETE("/:id", cosmos.Require(catalogue.PermMenuGroupsDelete), m.controller.deleteGroup)
		owner.POST("/:id/categories", cosmos.Require(catalogue.PermMenuCategoriesCreate), m.controller.createCategory)
		owner.GET("/:id/categories", cosmos.Require(catalogue.PermMenuCategoriesList), m.controller.listCategories)
		owner.PATCH("/:id/categories/:categoryId", cosmos.Require(catalogue.PermMenuCategoriesUpdate), m.controller.updateCategory) // #23 rename/hide/reorder
		owner.GET("/:id/items", cosmos.Require(catalogue.PermMenuItemsList), m.controller.listItems)
		owner.POST("/:id/items", cosmos.Require(catalogue.PermMenuItemsCreate), m.controller.createItem)
		// variation sets (sizes) + side sets (add-ons), #22 — composed once per group and shared
		// across items; an item attaches one by id via ItemInput.VariationSetID / SideSetID.
		owner.POST("/:id/variation-sets", cosmos.Require(catalogue.PermMenuVariationsCreate), m.controller.createVariationSet)
		owner.GET("/:id/variation-sets", cosmos.Require(catalogue.PermMenuVariationsList), m.controller.listVariationSets)
		owner.POST("/:id/side-sets", cosmos.Require(catalogue.PermMenuAddonsCreate), m.controller.createSideSet)
		owner.GET("/:id/side-sets", cosmos.Require(catalogue.PermMenuAddonsList), m.controller.listSideSets)
	}
	ownerItems := r.Group("/owner/items")
	ownerItems.Use(m.auth, m.requireEdit)
	{
		ownerItems.PATCH("/:itemId", cosmos.Require(catalogue.PermMenuItemsUpdate), m.controller.updateItem)
		ownerItems.DELETE("/:itemId", cosmos.Require(catalogue.PermMenuItemsDelete), m.controller.deleteItem)
	}

	// bulk actions over many dishes / many menus. Own prefixes so the static path never collides with the
	// /:itemId and /:id wildcards above (same reason as /owner/table-bulk). Each action is re-checked against
	// the single-row permission it stands for in the controller.
	itemBulk := r.Group("/owner/item-bulk")
	itemBulk.Use(m.auth, m.requireEdit)
	itemBulk.POST("", cosmos.RequireAny(catalogue.PermMenuItemsCreate, catalogue.PermMenuItemsUpdate, catalogue.PermMenuItemsDelete), m.controller.itemsBulk)
	groupBulk := r.Group("/owner/menu-group-bulk")
	groupBulk.Use(m.auth, m.requireEdit)
	groupBulk.POST("", cosmos.RequireAny(catalogue.PermMenuGroupsPublish, catalogue.PermMenuGroupsDelete), m.controller.groupsBulk)

	// kitchen 86-board — auth + sold-out
	kitchen := r.Group("/kitchen")
	kitchen.Use(m.auth, m.requireSoldOut)
	{
		kitchen.GET("/menu", cosmos.Require(catalogue.PermMenuAvailabilityView), m.controller.kitchenBoard)
		kitchen.GET("/items", cosmos.Require(catalogue.PermMenuAvailabilityView), m.controller.kitchenItems) // GAP 2: full named item list + per-size/add-on state
		kitchen.POST("/availability", cosmos.Require(catalogue.PermMenuAvailabilitySet), m.controller.setAvailability)
	}
}

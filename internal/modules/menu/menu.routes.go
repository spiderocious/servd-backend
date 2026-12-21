package menu

import (
	"context"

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
	guest.GET("/:tableToken", m.controller.guestMenu)

	// owner preview: the PUBLIC read (the signed token is the credential; read-only) …
	preview := r.Group("/menu-preview")
	if m.guestLimiter != nil {
		preview.Use(m.guestLimiter)
	}
	preview.GET("/:token", m.controller.guestPreview)
	// … and the AUTHED mint (owner + edit-menus), on its own path so it can't collide with /:id routes.
	previewLinks := r.Group("/owner/menu-preview-links")
	previewLinks.Use(m.auth, m.requireEdit)
	previewLinks.POST("", m.controller.createPreviewLink)

	// owner authoring — auth + edit-menus
	owner := r.Group("/owner/menu-groups")
	owner.Use(m.auth, m.requireEdit)
	{
		owner.GET("", m.controller.listGroups)
		owner.POST("", m.controller.createGroup)
		owner.PATCH("/:id", m.controller.updateGroup)
		owner.DELETE("/:id", m.controller.deleteGroup)
		owner.POST("/:id/categories", m.controller.createCategory)
		owner.GET("/:id/categories", m.controller.listCategories)
		owner.PATCH("/:id/categories/:categoryId", m.controller.updateCategory) // #23 rename/hide/reorder
		owner.GET("/:id/items", m.controller.listItems)
		owner.POST("/:id/items", m.controller.createItem)
		// variation sets (sizes) + side sets (add-ons), #22 — composed once per group and shared
		// across items; an item attaches one by id via ItemInput.VariationSetID / SideSetID.
		owner.POST("/:id/variation-sets", m.controller.createVariationSet)
		owner.GET("/:id/variation-sets", m.controller.listVariationSets)
		owner.POST("/:id/side-sets", m.controller.createSideSet)
		owner.GET("/:id/side-sets", m.controller.listSideSets)
	}
	ownerItems := r.Group("/owner/items")
	ownerItems.Use(m.auth, m.requireEdit)
	{
		ownerItems.PATCH("/:itemId", m.controller.updateItem)
		ownerItems.DELETE("/:itemId", m.controller.deleteItem)
	}

	// kitchen 86-board — auth + sold-out
	kitchen := r.Group("/kitchen")
	kitchen.Use(m.auth, m.requireSoldOut)
	{
		kitchen.GET("/menu", m.controller.kitchenBoard)
		kitchen.GET("/items", m.controller.kitchenItems) // GAP 2: full named item list + per-size/add-on state
		kitchen.POST("/availability", m.controller.setAvailability)
	}
}

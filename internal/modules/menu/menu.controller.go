package menu

import (
	"errors"
	"io"
	"strings"

	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// controller is the HTTP boundary (RFC §2d). Guest read is public (token-scoped); owner authoring
// + kitchen board resolve the tenant from the principal via the injected func.
type controller struct {
	svc       *service
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

// PrincipalFunc pulls (businessID, branchScope, userID) off the gin context.
type PrincipalFunc func(c *gin.Context) (businessID, branchScope, userID string, ok bool)

func newController(svc *service, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, ru: ru, principal: pf}
}

func (ct *controller) scope(c *gin.Context) (biz uuid.UUID, branch *uuid.UUID, user *uuid.UUID, ok bool) {
	bizS, branchS, userS, authed := ct.principal(c)
	if !authed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, nil, nil, false
	}
	b, err := uuid.Parse(bizS)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, nil, nil, false
	}
	if branchS != "" {
		if br, e := uuid.Parse(branchS); e == nil {
			branch = &br
		}
	}
	if userS != "" {
		if u, e := uuid.Parse(userS); e == nil {
			user = &u
		}
	}
	return b, branch, user, true
}

func (ct *controller) bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return false
	}
	return true
}

func (ct *controller) groupParam(c *gin.Context) (uuid.UUID, bool) {
	id, ok := parseID(c.Param("id"))
	if !ok {
		ct.ru.FailCode(c, codes.ReqValidation)
		return uuid.UUID{}, false
	}
	return id, true
}

// --- guest read (public) ---

func (ct *controller) guestMenu(c *gin.Context) {
	token := c.Param("tableToken")
	httpx.Result(ct.ru, c, ct.svc.GuestMenuByToken(c.Request.Context(), token))
}

// guestPreview serves a menu-preview token's payload (public, read-only; the token is the credential).
func (ct *controller) guestPreview(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.GuestPreview(c.Request.Context(), c.Param("token")))
}

// createPreviewLink mints a long-lived signed preview link for the caller's business (or one menu of it).
func (ct *controller) createPreviewLink(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	var in PreviewLinkReq
	if err := c.ShouldBindJSON(&in); err != nil && !errors.Is(err, io.EOF) {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.PreviewLink(c.Request.Context(), biz, in))
}

// --- owner authoring ---

func (ct *controller) listGroups(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListGroups(c.Request.Context(), biz))
}

func (ct *controller) createGroup(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	var in GroupInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateGroup(c.Request.Context(), biz, in))
}

func (ct *controller) updateGroup(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	gid, ok := ct.groupParam(c)
	if !ok {
		return
	}
	var in GroupInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.UpdateGroup(c.Request.Context(), biz, gid, in))
}

func (ct *controller) deleteGroup(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	gid, ok := ct.groupParam(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.DeleteGroup(c.Request.Context(), biz, gid))
}

func (ct *controller) createCategory(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	gid, ok := ct.groupParam(c)
	if !ok {
		return
	}
	var in CategoryInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateCategory(c.Request.Context(), biz, gid, in))
}

func (ct *controller) listCategories(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	gid, ok := ct.groupParam(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListCategories(c.Request.Context(), biz, gid))
}

// updateCategory renames / hides / reorders a category (#23). The category is addressed by its own
// id; its group doesn't change here.
func (ct *controller) updateCategory(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	categoryID, parsed := parseID(c.Param("categoryId"))
	if !parsed {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	var in CategoryInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.UpdateCategory(c.Request.Context(), biz, categoryID, in))
}

// --- variation / side sets (#22) ---

func (ct *controller) createVariationSet(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	gid, ok := ct.groupParam(c)
	if !ok {
		return
	}
	var in VariationSetInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateVariationSet(c.Request.Context(), biz, gid, in))
}

func (ct *controller) listVariationSets(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	gid, ok := ct.groupParam(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListVariationSets(c.Request.Context(), biz, gid))
}

func (ct *controller) createSideSet(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	gid, ok := ct.groupParam(c)
	if !ok {
		return
	}
	var in SideSetInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateSideSet(c.Request.Context(), biz, gid, in))
}

func (ct *controller) listSideSets(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	gid, ok := ct.groupParam(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListSideSets(c.Request.Context(), biz, gid))
}

func (ct *controller) listItems(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	gid, ok := ct.groupParam(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListItems(c.Request.Context(), biz, gid))
}

func (ct *controller) createItem(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	gid, ok := ct.groupParam(c)
	if !ok {
		return
	}
	var in ItemInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateItem(c.Request.Context(), biz, gid, in))
}

func (ct *controller) updateItem(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	itemID, parsed := parseID(c.Param("itemId"))
	if !parsed {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	var in ItemInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.UpdateItem(c.Request.Context(), biz, itemID, in))
}

func (ct *controller) deleteItem(c *gin.Context) {
	biz, _, _, ok := ct.scope(c)
	if !ok {
		return
	}
	itemID, parsed := parseID(c.Param("itemId"))
	if !parsed {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.DeleteItem(c.Request.Context(), biz, itemID))
}

// --- kitchen 86-board ---

func (ct *controller) kitchenBoard(c *gin.Context) {
	biz, branch, _, ok := ct.scope(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.KitchenBoard(c.Request.Context(), biz, branch))
}

func (ct *controller) kitchenItems(c *gin.Context) {
	biz, branch, _, ok := ct.scope(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.KitchenItems(c.Request.Context(), biz, branch))
}

func (ct *controller) setAvailability(c *gin.Context) {
	biz, _, user, ok := ct.scope(c)
	if !ok {
		return
	}
	var in AvailabilityInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetAvailability(c.Request.Context(), biz, in, user))
}

// --- bulk (many dishes / many menus) ---

// itemBulkPerm / groupBulkPerm map a bulk action to the single-row permission it stands for: a bulk
// action may never do what the same action on one row isn't allowed to.
var itemBulkPerm = map[string]catalogue.Perm{
	ItemBulkDuplicate:    catalogue.PermMenuItemsCreate,
	ItemBulkStatus:       catalogue.PermMenuItemsUpdate,
	ItemBulkMoveCategory: catalogue.PermMenuItemsUpdate,
	ItemBulkDelete:       catalogue.PermMenuItemsDelete,
}

var groupBulkPerm = map[string]catalogue.Perm{
	GroupBulkPublish:   catalogue.PermMenuGroupsPublish,
	GroupBulkUnpublish: catalogue.PermMenuGroupsPublish,
	GroupBulkDelete:    catalogue.PermMenuGroupsDelete,
}

func (ct *controller) itemsBulk(c *gin.Context) {
	biz, _, user, ok := ct.scope(c)
	if !ok {
		return
	}
	var req ItemBulkReq
	if !ct.bindJSON(c, &req) {
		return
	}
	if perm, known := itemBulkPerm[strings.TrimSpace(req.Action)]; known && !cosmos.Allowed(c, perm) {
		cosmos.Refuse(c, perm)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ItemsBulk(c.Request.Context(), biz, actorID(user), req))
}

func (ct *controller) groupsBulk(c *gin.Context) {
	biz, _, user, ok := ct.scope(c)
	if !ok {
		return
	}
	var req GroupBulkReq
	if !ct.bindJSON(c, &req) {
		return
	}
	if perm, known := groupBulkPerm[strings.TrimSpace(req.Action)]; known && !cosmos.Allowed(c, perm) {
		cosmos.Refuse(c, perm)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GroupsBulk(c.Request.Context(), biz, actorID(user), req))
}

func actorID(user *uuid.UUID) string {
	if user == nil {
		return ""
	}
	return user.String()
}

package menu

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Menu module codes (RFC §3c). SV-MENU-… namespace.
var (
	// guest + read
	CodeGuestMenu     = codes.New("SV-MENU-OK-0001", "menu.guest_menu", codes.SevOK, http.StatusOK)
	CodeGroups        = codes.New("SV-MENU-OK-0002", "menu.groups", codes.SevOK, http.StatusOK)
	CodeGroupSaved    = codes.New("SV-MENU-OK-0003", "menu.group_saved", codes.SevOK, http.StatusCreated)
	CodeGroupUpdated  = codes.New("SV-MENU-OK-0004", "menu.group_updated", codes.SevOK, http.StatusOK)
	CodeGroupRemoved  = codes.New("SV-MENU-OK-0005", "menu.group_removed", codes.SevOK, http.StatusOK)
	CodeCategorySaved = codes.New("SV-MENU-OK-0006", "menu.category_saved", codes.SevOK, http.StatusCreated)
	CodeItems         = codes.New("SV-MENU-OK-0007", "menu.items", codes.SevOK, http.StatusOK)
	// CodeCategories — a menu group's category list (FLAG-15): lets a client refetch category names
	// instead of losing them when it leaves the screen that created them.
	CodeCategories      = codes.New("SV-MENU-OK-0015", "menu.categories", codes.SevOK, http.StatusOK)
	CodeItemSaved       = codes.New("SV-MENU-OK-0008", "menu.item_saved", codes.SevOK, http.StatusCreated)
	CodeItemUpdated     = codes.New("SV-MENU-OK-0009", "menu.item_updated", codes.SevOK, http.StatusOK)
	CodeItemRemoved     = codes.New("SV-MENU-OK-0010", "menu.item_removed", codes.SevOK, http.StatusOK)
	CodeKitchenBoard    = codes.New("SV-MENU-OK-0011", "menu.kitchen_board", codes.SevOK, http.StatusOK)
	CodeAvailabilitySet = codes.New("SV-MENU-OK-0012", "menu.availability_set", codes.SevOK, http.StatusOK)
	CodeAddonSaved      = codes.New("SV-MENU-OK-0013", "menu.addon_saved", codes.SevOK, http.StatusCreated)
	CodeGroupDetail     = codes.New("SV-MENU-OK-0014", "menu.group_detail", codes.SevOK, http.StatusOK)
	// CodeKitchenItems — the kitchen's full named item list with per-size/add-on availability (GAP 2),
	// sold-out-reachable, so a kitchen screen has dish names + real ids to 86 by.
	CodeKitchenItems = codes.New("SV-MENU-OK-0016", "menu.kitchen_items", codes.SevOK, http.StatusOK)
	// variation/side set lists (#22): the owner Add-ons/Variations tab + the dish editor's set picker.
	CodeVariationSets = codes.New("SV-MENU-OK-0017", "menu.variation_sets", codes.SevOK, http.StatusOK)
	CodeSideSets      = codes.New("SV-MENU-OK-0018", "menu.side_sets", codes.SevOK, http.StatusOK)
	// CodeCategoryUpdated (#23): rename / hide / reorder an existing category (PATCH, 200 — distinct
	// from the 201 create).
	CodeCategoryUpdated = codes.New("SV-MENU-OK-0019", "menu.category_updated", codes.SevOK, http.StatusOK)

	// owner → guest preview (read-only, long-lived signed link)
	CodePreviewLink  = codes.New("SV-MENU-OK-0020", "menu.preview_link", codes.SevOK, http.StatusCreated)
	CodeGuestPreview = codes.New("SV-MENU-OK-0021", "menu.guest_preview", codes.SevOK, http.StatusOK)

	// bulk actions over many dishes / many menus (POST /owner/item-bulk, /owner/menu-group-bulk)
	CodeBulkDone = codes.New("SV-MENU-OK-0022", "menu.bulk_done", codes.SevOK, http.StatusOK)

	// failures
	CodeValidation    = codes.New("SV-MENU-ERR-0001", "menu.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeGroupNotFound = codes.New("SV-MENU-ERR-0002", "menu.group_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeItemNotFound  = codes.New("SV-MENU-ERR-0003", "menu.item_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeNoLiveMenu    = codes.New("SV-MENU-ERR-0004", "menu.no_live_menu", codes.SevNotFound, http.StatusNotFound)
	CodeBadToken      = codes.New("SV-MENU-ERR-0005", "menu.bad_token", codes.SevForbidden, http.StatusForbidden)
	CodePersist       = codes.New("SV-MENU-ERR-0006", "menu.persist", codes.SevServerFault, http.StatusInternalServerError)
	// CodeMenuClosed: the table's menus are live but none is being served at this moment (outside every
	// schedule window) — distinct from "nothing is published" (0004) so the guest is told to try later.
	CodeMenuClosed            = codes.New("SV-MENU-ERR-0008", "menu.closed", codes.SevNotFound, http.StatusNotFound)
	CodeBulkBadAction         = codes.New("SV-MENU-ERR-0009", "menu.bulk_bad_action", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeRestaurantUnavailable = codes.New("SV-MENU-ERR-0012", "menu.restaurant_unavailable", codes.SevForbidden, http.StatusForbidden)
	CodeBulkNothing           = codes.New("SV-MENU-ERR-0010", "menu.bulk_nothing", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBulkTooMany           = codes.New("SV-MENU-ERR-0011", "menu.bulk_too_many", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeCategoryNotFound      = codes.New("SV-MENU-ERR-0007", "menu.category_not_found", codes.SevNotFound, http.StatusNotFound) // #23 update a missing/foreign category
)

func init() {
	for k, v := range map[string]string{
		"menu.guest_menu":             "OK",
		"menu.groups":                 "OK",
		"menu.group_saved":            "Menu created.",
		"menu.group_updated":          "Menu updated.",
		"menu.group_removed":          "Menu removed.",
		"menu.category_saved":         "Category saved.",
		"menu.category_updated":       "Category updated.",
		"menu.category_not_found":     "We couldn't find that category.",
		"menu.items":                  "OK",
		"menu.categories":             "OK",
		"menu.item_saved":             "Item saved.",
		"menu.item_updated":           "Item updated.",
		"menu.item_removed":           "Item removed.",
		"menu.kitchen_board":          "OK",
		"menu.kitchen_items":          "OK",
		"menu.variation_sets":         "OK",
		"menu.side_sets":              "OK",
		"menu.availability_set":       "Updated.",
		"menu.addon_saved":            "Add-on saved.",
		"menu.group_detail":           "OK",
		"menu.preview_link":           "Preview link ready.",
		"menu.guest_preview":          "OK",
		"menu.validation":             "Please check the details you entered.",
		"menu.group_not_found":        "We couldn't find that menu.",
		"menu.item_not_found":         "We couldn't find that item.",
		"menu.no_live_menu":           "No menu is available right now.",
		"menu.closed":                 "The menu isn't being served right now.",
		"menu.bad_token":              "This table's menu link isn't active.",
		"menu.restaurant_unavailable": "This restaurant isn't taking orders through Servd right now.",
		"menu.persist":                "Something went wrong. Please try again.",
		"menu.bulk_done":              "Done.",
		"menu.bulk_bad_action":        "That bulk action is not supported.",
		"menu.bulk_nothing":           "Nothing selected to update.",
		"menu.bulk_too_many":          "That is too many at once. Select up to 500.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"menu.guest_menu", "menu.groups", "menu.group_saved", "menu.group_updated", "menu.group_removed",
		"menu.category_saved", "menu.category_updated", "menu.category_not_found",
		"menu.categories", "menu.items", "menu.item_saved", "menu.item_updated", "menu.item_removed",
		"menu.kitchen_board", "menu.kitchen_items", "menu.variation_sets", "menu.side_sets",
		"menu.availability_set", "menu.addon_saved", "menu.group_detail", "menu.preview_link", "menu.guest_preview",
		"menu.validation", "menu.group_not_found", "menu.item_not_found", "menu.no_live_menu", "menu.closed",
		"menu.bad_token", "menu.restaurant_unavailable", "menu.persist",
		"menu.bulk_done", "menu.bulk_bad_action", "menu.bulk_nothing", "menu.bulk_too_many",
	}
}

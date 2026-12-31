package order

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Order module codes (RFC §3d). SV-ORD-… namespace.
//
// Every logical branch of placing, tracking, advancing, serving, voiding an
// order — and every table-session and kitchen-ticket branch — carries a stable
// identity here, distinct from its HTTP status. Given a code you can name the
// exact branch that ran.
var (
	// ---- success: ordering ----
	CodeOrderPlaced   = codes.New("SV-ORD-OK-0001", "order.placed", codes.SevOK, http.StatusCreated)
	CodeOrderTrack    = codes.New("SV-ORD-OK-0002", "order.track", codes.SevOK, http.StatusOK)
	CodeOrderQuote    = codes.New("SV-ORD-OK-0056", "order.quote", codes.SevOK, http.StatusOK)
	CodeOrderDetail   = codes.New("SV-ORD-OK-0003", "order.detail", codes.SevOK, http.StatusOK)
	CodeOrderList     = codes.New("SV-ORD-OK-0004", "order.list", codes.SevOK, http.StatusOK)
	CodeOrderAdvanced = codes.New("SV-ORD-OK-0005", "order.advanced", codes.SevOK, http.StatusOK)
	CodeOrderServed   = codes.New("SV-ORD-OK-0006", "order.served", codes.SevOK, http.StatusOK)
	CodeOrderVoided   = codes.New("SV-ORD-OK-0007", "order.voided", codes.SevOK, http.StatusOK)
	CodePrepBumped    = codes.New("SV-ORD-OK-0008", "order.prep_bumped", codes.SevOK, http.StatusOK)

	// ---- success: table sessions ----
	CodeSessionOpened = codes.New("SV-ORD-OK-0020", "order.session_opened", codes.SevOK, http.StatusCreated)
	CodeSessionDetail = codes.New("SV-ORD-OK-0021", "order.session_detail", codes.SevOK, http.StatusOK)
	CodeSessionClosed = codes.New("SV-ORD-OK-0022", "order.session_closed", codes.SevOK, http.StatusOK)
	// GAP 9: the waiter floor plan + seating updates.
	CodeFloor          = codes.New("SV-ORD-OK-0023", "order.floor", codes.SevOK, http.StatusOK)
	CodeSessionUpdated = codes.New("SV-ORD-OK-0024", "order.session_updated", codes.SevOK, http.StatusOK)

	// ---- success: stations (GAP 7) ----
	CodeStationList    = codes.New("SV-ORD-OK-0050", "order.station_list", codes.SevOK, http.StatusOK)
	CodeStationSaved   = codes.New("SV-ORD-OK-0051", "order.station_saved", codes.SevOK, http.StatusCreated)
	CodeStationUpdated = codes.New("SV-ORD-OK-0052", "order.station_updated", codes.SevOK, http.StatusOK)
	CodeStationRemoved = codes.New("SV-ORD-OK-0053", "order.station_removed", codes.SevOK, http.StatusOK)
	CodeTicketRouted   = codes.New("SV-ORD-OK-0054", "order.ticket_routed", codes.SevOK, http.StatusOK)

	// CodeStaffOrderPlaced marks a waiter-entered order ("add to order"), distinct from the guest
	// placement code so the audit trail shows staff-entered orders.
	CodeStaffOrderPlaced = codes.New("SV-ORD-OK-0055", "order.staff_placed", codes.SevOK, http.StatusCreated)

	// ---- success: kitchen tickets ----
	CodeTicketList    = codes.New("SV-ORD-OK-0040", "order.ticket_list", codes.SevOK, http.StatusOK)
	CodeTicketDetail  = codes.New("SV-ORD-OK-0041", "order.ticket_detail", codes.SevOK, http.StatusOK)
	CodeTicketStarted = codes.New("SV-ORD-OK-0042", "order.ticket_started", codes.SevOK, http.StatusOK)
	CodeTicketReady   = codes.New("SV-ORD-OK-0043", "order.ticket_ready", codes.SevOK, http.StatusOK)
	CodeLineDone      = codes.New("SV-ORD-OK-0044", "order.line_done", codes.SevOK, http.StatusOK)

	// ---- failures: validation ----
	CodeValidation = codes.New("SV-ORD-ERR-0001", "order.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeEmptyOrder = codes.New("SV-ORD-ERR-0002", "order.empty", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadQty     = codes.New("SV-ORD-ERR-0003", "order.bad_qty", codes.SevBodyValidation, http.StatusUnprocessableEntity)

	// ---- failures: not found ----
	CodeOrderNotFound   = codes.New("SV-ORD-ERR-0010", "order.not_found", codes.SevNotFound, http.StatusNotFound)
	CodeTicketNotFound  = codes.New("SV-ORD-ERR-0011", "order.ticket_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeSessionNotFound = codes.New("SV-ORD-ERR-0012", "order.session_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeLineNotFound    = codes.New("SV-ORD-ERR-0013", "order.line_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeStationNotFound = codes.New("SV-ORD-ERR-0014", "order.station_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeTablePaused     = codes.New("SV-ORD-ERR-0051", "order.table_paused", codes.SevBusinessRule, http.StatusConflict)
	CodeTableNotFound   = codes.New("SV-ORD-ERR-0015", "order.table_not_found", codes.SevNotFound, http.StatusNotFound)

	// ---- failures: capability not wired ----
	CodeStaffOrderUnavailable = codes.New("SV-ORD-ERR-0016", "order.staff_order_unavailable", codes.SevConflict, http.StatusServiceUnavailable)

	// ---- failures: menu composition (guest order can't be priced) ----
	CodeItemUnavailable = codes.New("SV-ORD-ERR-0020", "order.item_unavailable", codes.SevConflict, http.StatusConflict)
	CodeItemNotOnMenu   = codes.New("SV-ORD-ERR-0021", "order.item_not_on_menu", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeVariationBad    = codes.New("SV-ORD-ERR-0022", "order.variation_bad", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeSideBad         = codes.New("SV-ORD-ERR-0023", "order.side_bad", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadToken        = codes.New("SV-ORD-ERR-0024", "order.bad_token", codes.SevForbidden, http.StatusForbidden)
	CodeNoLiveMenu      = codes.New("SV-ORD-ERR-0025", "order.no_live_menu", codes.SevNotFound, http.StatusNotFound)

	// ---- failures: lifecycle (illegal transition) ----
	CodeBadTransition    = codes.New("SV-ORD-ERR-0030", "order.bad_transition", codes.SevConflict, http.StatusConflict)
	CodeAlreadyServed    = codes.New("SV-ORD-ERR-0031", "order.already_served", codes.SevConflict, http.StatusConflict)
	CodeAlreadyVoided    = codes.New("SV-ORD-ERR-0032", "order.already_voided", codes.SevConflict, http.StatusConflict)
	CodeServeNotReady    = codes.New("SV-ORD-ERR-0033", "order.serve_not_ready", codes.SevConflict, http.StatusConflict)
	CodeSessionClosedErr = codes.New("SV-ORD-ERR-0034", "order.session_already_closed", codes.SevConflict, http.StatusConflict)

	// ---- failures: persistence ----
	CodePersist = codes.New("SV-ORD-ERR-0040", "order.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"order.placed":                  "Order placed.",
		"order.track":                   "OK",
		"order.quote":                   "OK",
		"order.detail":                  "OK",
		"order.list":                    "OK",
		"order.advanced":                "Order advanced.",
		"order.served":                  "Order served.",
		"order.voided":                  "Order cancelled.",
		"order.prep_bumped":             "Prep time extended.",
		"order.session_opened":          "Table session opened.",
		"order.session_detail":          "OK",
		"order.session_closed":          "Table session closed.",
		"order.floor":                   "OK",
		"order.session_updated":         "Table updated.",
		"order.station_list":            "OK",
		"order.station_saved":           "Station saved.",
		"order.station_updated":         "Station updated.",
		"order.station_removed":         "Station removed.",
		"order.ticket_routed":           "Ticket routed.",
		"order.staff_placed":            "Order added.",
		"order.station_not_found":       "We couldn't find that station.",
		"order.table_not_found":         "We couldn't find that table.",
		"order.table_paused":            "This table isn't taking orders right now. Please ask a member of staff.",
		"order.staff_order_unavailable": "Taking orders on behalf of a table isn't available right now.",
		"order.ticket_list":             "OK",
		"order.ticket_detail":           "OK",
		"order.ticket_started":          "Ticket started.",
		"order.ticket_ready":            "Ticket ready.",
		"order.line_done":               "Line marked done.",
		"order.validation":              "Some fields need attention.",
		"order.empty":                   "An order needs at least one item.",
		"order.bad_qty":                 "Quantity must be at least 1.",
		"order.not_found":               "We couldn't find that order.",
		"order.ticket_not_found":        "We couldn't find that ticket.",
		"order.session_not_found":       "We couldn't find that table session.",
		"order.line_not_found":          "We couldn't find that order line.",
		"order.item_unavailable":        "An item on your order just sold out.",
		"order.item_not_on_menu":        "An item on your order isn't on the live menu.",
		"order.variation_bad":           "A chosen option isn't valid for that item.",
		"order.side_bad":                "A chosen add-on isn't valid for that item.",
		"order.bad_token":               "That table code isn't valid.",
		"order.no_live_menu":            "This restaurant has no live menu right now.",
		"order.bad_transition":          "That order can't change to that state.",
		"order.already_served":          "That order was already served.",
		"order.already_voided":          "That order was cancelled.",
		"order.serve_not_ready":         "That order isn't ready to serve yet.",
		"order.session_already_closed":  "That table session is already closed.",
		"order.persist":                 "Something went wrong saving the order.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

// requiredMessageKeys lists every message key this module's codes depend on, so Init can assert the
// registry is complete at boot rather than failing at response time.
func requiredMessageKeys() []string {
	return []string{
		"order.placed", "order.track", "order.quote", "order.detail", "order.list", "order.advanced",
		"order.served", "order.voided", "order.prep_bumped",
		"order.session_opened", "order.session_detail", "order.session_closed",
		"order.floor", "order.session_updated",
		"order.station_list", "order.station_saved", "order.station_updated", "order.station_removed",
		"order.ticket_routed", "order.staff_placed", "order.station_not_found", "order.table_not_found", "order.table_paused",
		"order.staff_order_unavailable",
		"order.ticket_list", "order.ticket_detail", "order.ticket_started", "order.ticket_ready", "order.line_done",
		"order.validation", "order.empty", "order.bad_qty",
		"order.not_found", "order.ticket_not_found", "order.session_not_found", "order.line_not_found",
		"order.item_unavailable", "order.item_not_on_menu", "order.variation_bad", "order.side_bad",
		"order.bad_token", "order.no_live_menu",
		"order.bad_transition", "order.already_served", "order.already_voided", "order.serve_not_ready",
		"order.session_closed", "order.session_already_closed",
		"order.persist",
	}
}

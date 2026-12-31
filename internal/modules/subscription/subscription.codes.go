package subscription

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Subscription module codes (RFC §3f.iii-v, §3g.v, §6e). SV-SUB-… namespace. Each branch of the
// plan catalogue, the billing summary, change/cancel/pause/resume, invoices, and the renewal
// scheduler carries a distinct identity, separate from its HTTP status.
var (
	// success
	CodePlanList        = codes.New("SV-SUB-OK-0001", "subscription.plan_list", codes.SevOK, http.StatusOK)
	CodeBillingDetail   = codes.New("SV-SUB-OK-0002", "subscription.billing_detail", codes.SevOK, http.StatusOK)
	CodePlanChanged     = codes.New("SV-SUB-OK-0003", "subscription.plan_changed", codes.SevOK, http.StatusOK)
	CodeCancelScheduled = codes.New("SV-SUB-OK-0004", "subscription.cancel_scheduled", codes.SevOK, http.StatusOK)
	CodePaused          = codes.New("SV-SUB-OK-0005", "subscription.paused", codes.SevOK, http.StatusOK)
	CodeResumed         = codes.New("SV-SUB-OK-0006", "subscription.resumed", codes.SevOK, http.StatusOK)
	CodeInvoiceList     = codes.New("SV-SUB-OK-0007", "subscription.invoice_list", codes.SevOK, http.StatusOK)
	CodeInvoiceDetail   = codes.New("SV-SUB-OK-0008", "subscription.invoice_detail", codes.SevOK, http.StatusOK)
	CodeCardAuthSet     = codes.New("SV-SUB-OK-0009", "subscription.card_auth_set", codes.SevOK, http.StatusOK)
	// CodeCardSetupInitiated — a hosted add-card session was opened (FLAG-02); the view carries the
	// hostedUrl the owner is sent to. 201 (a new setup intent), distinct from 0009 (card now stored).
	CodeCardSetupInitiated = codes.New("SV-SUB-OK-0010", "subscription.card_setup_initiated", codes.SevOK, http.StatusCreated)
	// CodeBillingContactSet (#12): the billing contact email was set/cleared; the view echoes it.
	CodeBillingContactSet = codes.New("SV-SUB-OK-0011", "subscription.billing_contact_set", codes.SevOK, http.StatusOK)
	// CodeInvoicePdfReady — a presigned link to the invoice PDF was minted; the view carries the
	// short-lived download URL (note-01 #11 real documents, email 10 "View invoice").
	CodeInvoicePdfReady = codes.New("SV-SUB-OK-0012", "subscription.invoice_pdf_ready", codes.SevOK, http.StatusOK)

	// validation
	CodeValidation = codes.New("SV-SUB-ERR-0001", "subscription.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadCycle   = codes.New("SV-SUB-ERR-0002", "subscription.bad_cycle", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadPause   = codes.New("SV-SUB-ERR-0003", "subscription.bad_pause_window", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	// CodeBillingEmailUndeliverable — the provider rejected the billing email because its domain can't
	// receive mail, so receipts/payment notices would never arrive (sprint 016). A clean 422 on the
	// email field, not a provider-down: the owner fixes their billing contact and retries.
	CodeBillingEmailUndeliverable = codes.New("SV-SUB-ERR-0004", "subscription.billing_email_undeliverable", codes.SevBodyValidation, http.StatusUnprocessableEntity)

	// not found
	CodePlanNotFound    = codes.New("SV-SUB-ERR-0010", "subscription.plan_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeSubNotFound     = codes.New("SV-SUB-ERR-0011", "subscription.not_found", codes.SevNotFound, http.StatusNotFound)
	CodeInvoiceNotFound = codes.New("SV-SUB-ERR-0012", "subscription.invoice_not_found", codes.SevNotFound, http.StatusNotFound)

	// state-machine conflicts (RFC §3g.v)
	CodeNotPausable   = codes.New("SV-SUB-ERR-0020", "subscription.not_pausable", codes.SevConflict, http.StatusConflict)
	CodeNotResumable  = codes.New("SV-SUB-ERR-0021", "subscription.not_resumable", codes.SevConflict, http.StatusConflict)
	CodeAlreadyOnPlan = codes.New("SV-SUB-ERR-0022", "subscription.already_on_plan", codes.SevConflict, http.StatusConflict)
	CodeNoCardOnFile  = codes.New("SV-SUB-ERR-0023", "subscription.no_card_on_file", codes.SevConflict, http.StatusConflict)
	CodeCancelled     = codes.New("SV-SUB-ERR-0024", "subscription.cancelled", codes.SevConflict, http.StatusConflict)

	// feature gate (RFC §3f.iv — plan gates features/limits)
	CodeFeatureLocked = codes.New("SV-SUB-ERR-0030", "subscription.feature_locked", codes.SevForbidden, http.StatusForbidden)
	CodeLimitReached  = codes.New("SV-SUB-ERR-0031", "subscription.limit_reached", codes.SevForbidden, http.StatusForbidden)

	// provider / persistence
	CodeProviderDown = codes.New("SV-SUB-ERR-0040", "subscription.provider_error", codes.SevServerFault, http.StatusBadGateway)
	CodePersist      = codes.New("SV-SUB-ERR-0041", "subscription.persist", codes.SevServerFault, http.StatusInternalServerError)
	// CodeStorageUnavailable — object storage isn't configured or is unreachable, so the invoice PDF
	// can't be rendered/stored/served right now. A clean 503, distinct from a persistence fault.
	CodeStorageUnavailable = codes.New("SV-SUB-ERR-0042", "subscription.storage_unavailable", codes.SevServerFault, http.StatusServiceUnavailable)
)

func init() {
	for k, v := range map[string]string{
		"subscription.plan_list":            "OK",
		"subscription.billing_detail":       "OK",
		"subscription.plan_changed":         "Your plan has been updated.",
		"subscription.cancel_scheduled":     "Your subscription will end at the close of this billing period.",
		"subscription.paused":               "Your subscription is paused.",
		"subscription.resumed":              "Your subscription is active again.",
		"subscription.invoice_list":         "OK",
		"subscription.invoice_detail":       "OK",
		"subscription.card_auth_set":        "Your card has been saved for billing.",
		"subscription.card_setup_initiated": "Continue to add your card securely.",
		"subscription.billing_contact_set":  "Billing contact updated.",
		"subscription.invoice_pdf_ready":    "OK",
		"subscription.storage_unavailable":  "Invoice downloads are temporarily unavailable. Please try again shortly.",
		"subscription.validation":           "Some fields need attention.",
		"subscription.bad_cycle":            "Choose monthly, quarterly, or annual.",
		"subscription.bad_pause_window":     "A subscription can be paused for up to 3 months.",
		"subscription.plan_not_found":       "We couldn't find that plan.",
		"subscription.not_found":            "We couldn't find your subscription.",
		"subscription.invoice_not_found":    "We couldn't find that invoice.",
		"subscription.not_pausable":         "Only an active subscription can be paused.",
		"subscription.not_resumable":        "Only a paused subscription can be resumed.",
		"subscription.already_on_plan":      "You're already on that plan and cycle.",
		"subscription.no_card_on_file":      "Add a card before changing your plan.",
		"subscription.cancelled":            "This subscription has been cancelled.",
		"subscription.feature_locked":       "That feature isn't included in your plan.",
		"subscription.limit_reached":        "You've reached your plan's limit. Upgrade to add more.",
		"subscription.provider_error":       "The payment provider is unavailable. Please try again.",
		"subscription.persist":              "Something went wrong with billing.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"subscription.plan_list", "subscription.billing_detail", "subscription.plan_changed",
		"subscription.cancel_scheduled", "subscription.paused", "subscription.resumed",
		"subscription.invoice_list", "subscription.invoice_detail", "subscription.card_auth_set",
		"subscription.card_setup_initiated", "subscription.billing_contact_set",
		"subscription.invoice_pdf_ready", "subscription.storage_unavailable",
		"subscription.validation", "subscription.bad_cycle", "subscription.bad_pause_window",
		"subscription.plan_not_found", "subscription.not_found", "subscription.invoice_not_found",
		"subscription.not_pausable", "subscription.not_resumable", "subscription.already_on_plan",
		"subscription.no_card_on_file", "subscription.cancelled", "subscription.feature_locked",
		"subscription.limit_reached", "subscription.provider_error", "subscription.persist",
	}
}

package payment

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Payment module codes (RFC §6b, §6f, §6g). SV-PAY-… namespace. Each branch of initiate / capture /
// cash / refund / webhook carries a distinct identity, separate from its HTTP status.
var (
	// success
	CodeChargeInitiated = codes.New("SV-PAY-OK-0001", "payment.charge_initiated", codes.SevOK, http.StatusCreated)
	CodePaymentDetail   = codes.New("SV-PAY-OK-0002", "payment.detail", codes.SevOK, http.StatusOK)
	CodePaymentList     = codes.New("SV-PAY-OK-0003", "payment.list", codes.SevOK, http.StatusOK)
	CodeCashRecorded    = codes.New("SV-PAY-OK-0004", "payment.cash_recorded", codes.SevOK, http.StatusCreated)
	CodeRefunded        = codes.New("SV-PAY-OK-0005", "payment.refunded", codes.SevOK, http.StatusOK)
	CodeWebhookAccepted = codes.New("SV-PAY-OK-0006", "payment.webhook_accepted", codes.SevOK, http.StatusOK)
	CodeCaptured        = codes.New("SV-PAY-OK-0007", "payment.captured", codes.SevOK, http.StatusOK)

	// validation
	CodeValidation = codes.New("SV-PAY-ERR-0001", "payment.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadAmount  = codes.New("SV-PAY-ERR-0002", "payment.bad_amount", codes.SevBodyValidation, http.StatusUnprocessableEntity)

	// not found
	CodeOrderNotFound   = codes.New("SV-PAY-ERR-0010", "payment.order_not_found", codes.SevNotFound, http.StatusNotFound)
	CodePaymentNotFound = codes.New("SV-PAY-ERR-0011", "payment.not_found", codes.SevNotFound, http.StatusNotFound)

	// conflicts / provider
	CodeAlreadyPaid   = codes.New("SV-PAY-ERR-0020", "payment.already_paid", codes.SevConflict, http.StatusConflict)
	CodeProviderDown  = codes.New("SV-PAY-ERR-0021", "payment.provider_error", codes.SevServerFault, http.StatusBadGateway)
	CodeRefundTooMuch = codes.New("SV-PAY-ERR-0022", "payment.refund_too_much", codes.SevConflict, http.StatusConflict)
	CodeNotRefundable = codes.New("SV-PAY-ERR-0023", "payment.not_refundable", codes.SevConflict, http.StatusConflict)
	// CodeAmountMismatch: the provider reports a settled charge whose amount differs from the amount
	// Servd stored for this payment. We refuse to capture (fulfilling the wrong total is the exact
	// hazard the provider docs warn about) — the payment is held for review, not marked paid.
	CodeAmountMismatch = codes.New("SV-PAY-ERR-0024", "payment.amount_mismatch", codes.SevConflict, http.StatusConflict)
	// CodeRefundChargeRefMissing: a Bachs payment can only be refunded once its charge id ("ch_...",
	// stored in charge_ref) has been captured on verify/webhook. Refunding before that would send the
	// wrong identifier (the checkout_id), so we fail cleanly instead — the refund can be retried once the
	// charge settles and the charge_ref lands. Sprint 016.
	CodeRefundChargeRefMissing = codes.New("SV-PAY-ERR-0025", "payment.refund_charge_ref_missing", codes.SevConflict, http.StatusConflict)

	// webhook
	// The refund would take more than the business holds in settled + clearing funds (e.g. money already paid out).
	CodeRefundFundsShort = codes.New("SV-PAY-ERR-0026", "payment.refund_funds_short", codes.SevConflict, http.StatusConflict)

	// The provider answered 4xx (e.g. Bachs: a charge that is already partially refunded cannot be refunded again).
	// CodeOrderVoided: a cancelled order cannot be charged or settled (QA-51).
	CodeOrderVoided            = codes.New("SV-PAY-ERR-0028", "payment.order_voided", codes.SevConflict, http.StatusConflict)
	CodeRefundProviderDeclined = codes.New("SV-PAY-ERR-0027", "payment.refund_provider_declined", codes.SevConflict, http.StatusConflict)

	CodeWebhookBadSig = codes.New("SV-PAY-ERR-0030", "payment.webhook_bad_signature", codes.SevForbidden, http.StatusUnauthorized)

	// persistence
	CodePersist = codes.New("SV-PAY-ERR-0040", "payment.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"payment.charge_initiated":         "Payment started.",
		"payment.detail":                   "OK",
		"payment.list":                     "OK",
		"payment.cash_recorded":            "Cash payment recorded.",
		"payment.refunded":                 "Refund issued.",
		"payment.webhook_accepted":         "OK",
		"payment.captured":                 "Payment captured.",
		"payment.validation":               "Some fields need attention.",
		"payment.bad_amount":               "The amount isn't valid.",
		"payment.order_not_found":          "We couldn't find that order.",
		"payment.not_found":                "We couldn't find that payment.",
		"payment.already_paid":             "That order is already paid.",
		"payment.order_voided":             "That order was cancelled, so it can't take a payment.",
		"payment.provider_error":           "The payment provider is unavailable. Please try again.",
		"payment.refund_too_much":          "A refund can't exceed what was paid.",
		"payment.not_refundable":           "That payment can't be refunded.",
		"payment.amount_mismatch":          "The paid amount doesn't match this order. We're reviewing it.",
		"payment.webhook_bad_signature":    "Invalid webhook signature.",
		"payment.refund_provider_declined": "The payment provider declined this refund. This payment may already have been refunded.",
		"payment.refund_funds_short":       "There isn't enough balance to cover this refund right now.",
		"payment.persist":                  "Something went wrong with the payment.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"payment.charge_initiated", "payment.detail", "payment.list", "payment.cash_recorded",
		"payment.refunded", "payment.webhook_accepted", "payment.captured",
		"payment.validation", "payment.bad_amount", "payment.order_not_found", "payment.not_found",
		"payment.already_paid", "payment.order_voided", "payment.provider_error", "payment.refund_too_much", "payment.not_refundable",
		"payment.amount_mismatch", "payment.webhook_bad_signature", "payment.persist", "payment.refund_funds_short", "payment.refund_provider_declined",
	}
}

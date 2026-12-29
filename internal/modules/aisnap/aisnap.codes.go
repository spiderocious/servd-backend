package aisnap

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// AI-Snap module codes (RFC §9a.xiv, §10g, ui-detail §4.4d). SV-SNAP-… namespace. Each branch of
// upload → extract → review → publish carries a distinct identity, separate from its HTTP status.
var (
	// success
	CodeJobCreated   = codes.New("SV-SNAP-OK-0001", "aisnap.job_created", codes.SevOK, http.StatusCreated)
	CodeJobDetail    = codes.New("SV-SNAP-OK-0002", "aisnap.job_detail", codes.SevOK, http.StatusOK)
	CodeJobList      = codes.New("SV-SNAP-OK-0003", "aisnap.job_list", codes.SevOK, http.StatusOK)
	CodePublished    = codes.New("SV-SNAP-OK-0004", "aisnap.published", codes.SevOK, http.StatusOK)
	// RFC-002: CreateJob now ENQUEUES + returns `extracting` (async) rather than extracting inline and
	// returning `review`. Distinct 202-ish identity so the trail shows "queued for the worker".
	CodeJobQueued = codes.New("SV-SNAP-OK-0005", "aisnap.job_queued", codes.SevOK, http.StatusAccepted)

	// validation
	CodeValidation = codes.New("SV-SNAP-ERR-0001", "aisnap.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeNoImages   = codes.New("SV-SNAP-ERR-0002", "aisnap.no_images", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeNoneSelected = codes.New("SV-SNAP-ERR-0003", "aisnap.none_selected", codes.SevBodyValidation, http.StatusUnprocessableEntity)

	// feature gate (RFC §10g — RequireFeature(ai_snap))
	CodeFeatureLocked = codes.New("SV-SNAP-ERR-0010", "aisnap.feature_locked", codes.SevForbidden, http.StatusForbidden)

	// not found / state
	CodeJobNotFound     = codes.New("SV-SNAP-ERR-0020", "aisnap.job_not_found", codes.SevNotFound, http.StatusNotFound)
	CodeNotReviewable   = codes.New("SV-SNAP-ERR-0021", "aisnap.not_reviewable", codes.SevConflict, http.StatusConflict)
	CodeAlreadyPublished = codes.New("SV-SNAP-ERR-0022", "aisnap.already_published", codes.SevConflict, http.StatusConflict)

	// provider / persistence
	CodeExtractFailed = codes.New("SV-SNAP-ERR-0030", "aisnap.extract_failed", codes.SevServerFault, http.StatusBadGateway)
	CodePublishFailed = codes.New("SV-SNAP-ERR-0031", "aisnap.publish_failed", codes.SevServerFault, http.StatusInternalServerError)
	// RFC-002: the model couldn't produce VALID output within the 3-attempt budget — distinct from a
	// hard provider/transport failure (CodeExtractFailed), so the trail separates "AI gave bad output
	// 3×" from "provider died". Both land the job in `failed`; the failureReason carries the detail.
	CodeExtractExhausted = codes.New("SV-SNAP-ERR-0032", "aisnap.extract_exhausted", codes.SevServerFault, http.StatusBadGateway)
	// The photo is not a menu at all (a food photo, a person…) — a clean, specific result, not an AI fault.
	CodeNotAMenu = codes.New("SV-SNAP-ERR-0033", "aisnap.not_a_menu", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodePersist          = codes.New("SV-SNAP-ERR-0040", "aisnap.persist", codes.SevServerFault, http.StatusInternalServerError)
)

func init() {
	for k, v := range map[string]string{
		"aisnap.job_created":       "We're reading your menu photo.",
		"aisnap.job_queued":        "We're reading your menu photo.",
		"aisnap.job_detail":        "OK",
		"aisnap.job_list":          "OK",
		"aisnap.published":         "Dishes added to your menu.",
		"aisnap.validation":        "Some fields need attention.",
		"aisnap.no_images":         "Add at least one menu photo.",
		"aisnap.none_selected":     "Select at least one dish to publish.",
		"aisnap.feature_locked":    "AI-Snap isn't included in your plan. Upgrade to use it.",
		"aisnap.job_not_found":     "We couldn't find that AI-Snap job.",
		"aisnap.not_reviewable":    "This job isn't ready for review yet.",
		"aisnap.already_published": "This job has already been published.",
		"aisnap.extract_failed":    "We couldn't read that menu photo. Try a clearer image.",
		"aisnap.extract_exhausted": "We couldn't read that menu photo. Try a clearer image.",
		"aisnap.publish_failed":    "Something went wrong adding the dishes.",
		"aisnap.not_a_menu":        "That photo doesn't look like a menu. Try a clear photo of your printed menu.",
		"aisnap.persist":           "Something went wrong with AI-Snap.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"aisnap.job_created", "aisnap.job_queued", "aisnap.job_detail", "aisnap.job_list", "aisnap.published",
		"aisnap.validation", "aisnap.no_images", "aisnap.none_selected", "aisnap.feature_locked",
		"aisnap.job_not_found", "aisnap.not_reviewable", "aisnap.already_published",
		"aisnap.extract_failed", "aisnap.extract_exhausted", "aisnap.publish_failed", "aisnap.persist", "aisnap.not_a_menu",
	}
}

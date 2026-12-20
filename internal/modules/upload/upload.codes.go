package upload

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Upload module codes (FLAG-14 + sprint-008 §4A). SV-UPLOAD-… namespace. Mints a presigned upload
// target behind the BlobStorage provider seam; the upload bytes never pass through the API. §4A
// generalizes the endpoint (any authenticated caller, rate-limited, kind allow-list), so the
// validation branches are split per cause — each a DISTINCT identity, per the code system, so the
// trail shows WHICH guard rejected an upload (missing field vs unknown kind vs unsupported type vs
// over the size cap).
var (
	CodePresigned = codes.New("SV-UPLOAD-OK-0001", "upload.presigned", codes.SevOK, http.StatusOK)

	CodeValidation  = codes.New("SV-UPLOAD-ERR-0001", "upload.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadType     = codes.New("SV-UPLOAD-ERR-0002", "upload.bad_content_type", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeUnknownKind = codes.New("SV-UPLOAD-ERR-0003", "upload.unknown_kind", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeTooLarge    = codes.New("SV-UPLOAD-ERR-0004", "upload.too_large", codes.SevBodyValidation, http.StatusRequestEntityTooLarge)
	CodeProvider    = codes.New("SV-UPLOAD-ERR-0010", "upload.provider", codes.SevUpstream, http.StatusBadGateway)
)

func init() {
	for k, v := range map[string]string{
		"upload.presigned":        "OK",
		"upload.validation":       "Please check the upload details.",
		"upload.bad_content_type": "That file type isn't supported.",
		"upload.unknown_kind":     "That upload type isn't allowed.",
		"upload.too_large":        "That file is too large.",
		"upload.provider":         "We couldn't prepare the upload. Please try again.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{
		"upload.presigned", "upload.validation", "upload.bad_content_type",
		"upload.unknown_kind", "upload.too_large", "upload.provider",
	}
}

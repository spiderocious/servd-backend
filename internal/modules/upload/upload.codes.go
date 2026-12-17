package upload

import (
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

// Upload module codes (FLAG-14). SV-UPLOAD-… namespace. Mints a presigned upload target behind the
// BlobStorage provider seam; the upload bytes never pass through the API.
var (
	CodePresigned = codes.New("SV-UPLOAD-OK-0001", "upload.presigned", codes.SevOK, http.StatusOK)

	CodeValidation = codes.New("SV-UPLOAD-ERR-0001", "upload.validation", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeBadType    = codes.New("SV-UPLOAD-ERR-0002", "upload.bad_content_type", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeProvider   = codes.New("SV-UPLOAD-ERR-0010", "upload.provider", codes.SevUpstream, http.StatusBadGateway)
)

func init() {
	for k, v := range map[string]string{
		"upload.presigned":        "OK",
		"upload.validation":       "Please check the upload details.",
		"upload.bad_content_type": "That file type isn't supported.",
		"upload.provider":         "We couldn't prepare the upload. Please try again.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

func requiredMessageKeys() []string {
	return []string{"upload.presigned", "upload.validation", "upload.bad_content_type", "upload.provider"}
}

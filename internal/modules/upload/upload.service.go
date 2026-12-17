package upload

import (
	"context"
	"log/slog"
	"path"
	"strings"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// allowedImageTypes are the content types the upload endpoint accepts today (AI-Snap menu photos +
// menu/item images). Kept deliberately narrow — the only consumers are image uploads. Widen here (and
// extForType) when a real non-image upload need appears.
var allowedImageTypes = map[string]string{
	"image/jpeg": "jpg",
	"image/jpg":  "jpg",
	"image/png":  "png",
	"image/webp": "webp",
	"image/heic": "heic",
}

type service struct {
	storage Storage
	log     *slog.Logger
}

func NewService(storage Storage, log *slog.Logger) *service {
	return &service{storage: storage, log: log}
}

func fail(c codes.Code) httpx.ServiceResult[PresignView] {
	return httpx.Err[PresignView](httpx.NewFailure(c))
}
func failFields(c codes.Code, f map[string]string) httpx.ServiceResult[PresignView] {
	return httpx.Err[PresignView](httpx.NewFailure(c).WithFields(f))
}

// Presign validates the request, resolves the active storage provider, and returns a presigned
// upload target plus the ref the object will have afterwards (FLAG-14). The bytes never touch the
// API — the client PUTs directly to the returned URL, then passes PublicURL as an imageRef.
func (s *service) Presign(ctx context.Context, businessID uuid.UUID, req PresignReq) httpx.ServiceResult[PresignView] {
	ct := strings.ToLower(strings.TrimSpace(req.ContentType))
	if ct == "" {
		return failFields(CodeValidation, map[string]string{"contentType": "required"})
	}
	ext, ok := allowedImageTypes[ct]
	if !ok {
		return fail(CodeBadType)
	}
	// Prefer the filename's own extension when present and consistent; else fall back to the
	// content-type's canonical extension.
	if fn := strings.TrimSpace(req.Filename); fn != "" {
		if e := strings.TrimPrefix(strings.ToLower(path.Ext(fn)), "."); e != "" {
			ext = e
		}
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "upload"
	}
	// keep the kind a safe, single path segment
	if strings.ContainsAny(kind, "/\\..") {
		return failFields(CodeValidation, map[string]string{"kind": "invalid"})
	}

	store, err := s.storage.Storage(ctx)
	if err != nil {
		return httpx.Err[PresignView](httpx.NewFailure(CodeProvider).WithDiagnostic("resolve storage: " + err.Error()))
	}
	target, err := store.PresignUpload(ctx, providers.UploadRequest{
		BusinessID: businessID.String(), Kind: kind, ContentType: ct, Ext: ext,
	})
	if err != nil {
		return httpx.Err[PresignView](httpx.NewFailure(CodeProvider).WithDiagnostic("presign: " + err.Error()))
	}
	return httpx.Ok(PresignView{
		UploadURL: target.UploadURL, Method: target.Method, Headers: target.Headers,
		ObjectRef: target.ObjectRef, PublicURL: target.PublicURL, ExpiresIn: target.ExpiresIn,
	}, CodePresigned)
}

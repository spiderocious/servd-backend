package upload

import (
	"context"
	"log/slog"
	"path"
	"strings"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/providers"
)

// imageTypes are the content types the image upload kinds accept (AI-Snap menu photos, menu/item
// photos, logos, avatars). The value is the canonical extension used when the filename carries none.
// Kept narrow on purpose — every allow-listed kind today is an image. A future non-image kind adds its
// own type set here without touching the image kinds.
var imageTypes = map[string]string{
	"image/jpeg": "jpg",
	"image/jpg":  "jpg",
	"image/png":  "png",
	"image/webp": "webp",
	"image/heic": "heic",
}

// menuSourceTypes are what AI-Snap accepts: the image types plus PDF (C-05 — the model reads a PDF page by page).
var menuSourceTypes = func() map[string]string {
	m := map[string]string{"application/pdf": "pdf"}
	for k, v := range imageTypes {
		m[k] = v
	}
	return m
}()

// kindPolicy is what a single allow-listed upload kind permits: its accepted content types and a size
// cap. The cap is ADVISORY in v1 — a presigned PUT can't enforce a byte ceiling without signing a
// content-length condition (R2/S3 don't on a simple presigned PUT), so we record the intended cap and
// rely on the object store's own max-object limit for the hard stop. Documented as advisory in the RFC.
type kindPolicy struct {
	types    map[string]string
	maxBytes int64
}

// uploadKinds is the allow-list that replaces the old free-form kind segment (§4A.ii). Generalizing
// the endpoint means more callers, so a kind must be explicitly listed with its accepted types + cap;
// an unknown kind is a validation failure, never a silent default. Add new kinds here as flows need
// them.
var uploadKinds = map[string]kindPolicy{
	"menu-photo": {types: imageTypes, maxBytes: 8 << 20},
	"logo":       {types: imageTypes, maxBytes: 4 << 20},
	"avatar":     {types: imageTypes, maxBytes: 2 << 20},
	"aisnap":     {types: menuSourceTypes, maxBytes: 12 << 20},
	"support":    {types: imageTypes, maxBytes: 10 << 20},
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

// Presign validates the request against the kind allow-list, resolves the active storage provider, and
// returns a presigned upload target plus the ref the object will have afterwards (FLAG-14 / §4A). The
// bytes never touch the API — the client PUTs directly to the returned URL, then passes PublicURL as a
// ref to whatever endpoint needs the file.
//
// businessScope scopes the object key so one tenant's uploads never collide with another's. It is the
// caller's business id for a tenant-scoped audience (owner/staff); for an audience with no business
// (e.g. a platform admin) it is empty, and the key falls under a neutral "platform" prefix. Either way
// the key carries an unguessable random segment, so isolation holds.
func (s *service) Presign(ctx context.Context, businessScope string, req PresignReq) httpx.ServiceResult[PresignView] {
	// Kind must be on the allow-list (§4A.ii) — an unknown kind is rejected, never defaulted.
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		return failFields(CodeValidation, map[string]string{"kind": "required"})
	}
	policy, ok := uploadKinds[kind]
	if !ok {
		return failFields(CodeUnknownKind, map[string]string{"kind": "not allowed"})
	}

	ct := strings.ToLower(strings.TrimSpace(req.ContentType))
	if ct == "" {
		return failFields(CodeValidation, map[string]string{"contentType": "required"})
	}
	ext, ok := policy.types[ct]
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

	// Advisory size cap (§4A.ii): if the client declared a size and it already exceeds the kind's cap,
	// reject up front rather than mint a URL for a doomed upload. The object store's own max-object
	// limit is the hard backstop for a client that lies or omits the size.
	if req.SizeBytes > 0 && policy.maxBytes > 0 && req.SizeBytes > policy.maxBytes {
		return failFields(CodeTooLarge, map[string]string{"size": "exceeds the limit for this kind"})
	}

	biz := strings.TrimSpace(businessScope)
	if biz == "" {
		biz = "platform" // neutral scope for an audience with no business (e.g. platform admin)
	}

	store, err := s.storage.Storage(ctx)
	if err != nil {
		return httpx.Err[PresignView](httpx.NewFailure(CodeProvider).WithDiagnostic("resolve storage: " + err.Error()))
	}
	target, err := store.PresignUpload(ctx, providers.UploadRequest{
		BusinessID: biz, Kind: kind, ContentType: ct, Ext: ext,
	})
	if err != nil {
		return httpx.Err[PresignView](httpx.NewFailure(CodeProvider).WithDiagnostic("presign: " + err.Error()))
	}
	return httpx.Ok(PresignView{
		UploadURL: target.UploadURL, Method: target.Method, Headers: target.Headers,
		ObjectRef: target.ObjectRef, PublicURL: target.PublicURL, ExpiresIn: target.ExpiresIn,
	}, CodePresigned)
}

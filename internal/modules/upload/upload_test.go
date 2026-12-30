package upload

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// fakeStorageResolver resolves to a MockStorage, satisfying the Storage seam without the registry.
type fakeStorageResolver struct{ s providers.BlobStorage }

func (f fakeStorageResolver) Storage(ctx context.Context) (providers.BlobStorage, error) {
	return f.s, nil
}

// discardLog is a non-nil logger that drops everything — the mock storage logs on every call, and
// logging.FromContext dereferences the base logger, so a nil one would panic.
func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newSvc() *service {
	return NewService(fakeStorageResolver{s: providers.NewMockStorage(discardLog())}, discardLog())
}

func TestPresign_HappyPath(t *testing.T) {
	biz := uuid.New()
	res := newSvc().Presign(context.Background(), biz.String(), PresignReq{
		Kind: "aisnap", ContentType: "image/jpeg", Filename: "menu.jpg",
	})
	if !res.IsOk() {
		t.Fatalf("presign failed: %s / %s", res.Failure().Code.Identity, res.Failure().Diagnostic)
	}
	if res.SuccessCode().Identity != CodePresigned.Identity {
		t.Fatalf("want %s, got %s", CodePresigned.Identity, res.SuccessCode().Identity)
	}
	v := res.Value()
	if v.UploadURL == "" || v.PublicURL == "" || v.ObjectRef == "" {
		t.Fatalf("expected a full target, got %+v", v)
	}
	// the object key must be tenant-scoped so one business's uploads can't collide with another's
	if !strings.Contains(v.ObjectRef, biz.String()) {
		t.Fatalf("objectRef should be scoped to the business id, got %q", v.ObjectRef)
	}
	if !strings.HasPrefix(v.ObjectRef, "aisnap/") {
		t.Fatalf("objectRef should sit under the requested kind, got %q", v.ObjectRef)
	}
	if !strings.HasSuffix(v.ObjectRef, ".jpg") {
		t.Fatalf("objectRef should carry the file extension, got %q", v.ObjectRef)
	}
}

func TestPresign_RejectsNonImage(t *testing.T) {
	// A Word document is neither an image nor a PDF — rejected for every kind.
	res := newSvc().Presign(context.Background(), uuid.NewString(), PresignReq{Kind: "aisnap", ContentType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document"})
	if res.IsOk() || res.Failure().Code.Identity != CodeBadType.Identity {
		t.Fatalf("want bad-content-type, got %+v", res.Failure())
	}
}

// C-05: AI-Snap accepts a PDF menu; an ordinary image kind (logo) still does not.
func TestPresign_AisnapAcceptsPdfButLogoDoesNot(t *testing.T) {
	ok := newSvc().Presign(context.Background(), uuid.NewString(), PresignReq{Kind: "aisnap", ContentType: "application/pdf", Filename: "menu.pdf"})
	if !ok.IsOk() || !strings.HasSuffix(ok.Value().ObjectRef, ".pdf") {
		t.Fatalf("aisnap must accept a pdf, got %+v", ok)
	}
	no := newSvc().Presign(context.Background(), uuid.NewString(), PresignReq{Kind: "logo", ContentType: "application/pdf"})
	if no.IsOk() || no.Failure().Code.Identity != CodeBadType.Identity {
		t.Fatalf("logo must reject a pdf")
	}
}

func TestPresign_RequiresContentType(t *testing.T) {
	res := newSvc().Presign(context.Background(), uuid.NewString(), PresignReq{Kind: "aisnap"})
	if res.IsOk() || res.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("want validation, got %+v", res.Failure())
	}
}

// TestPresign_RejectsUnknownKind: §4A pins kind to an allow-list, so a free-form / traversal kind is a
// distinct unknown-kind failure (not a generic validation error, and never a silent default).
func TestPresign_RejectsUnknownKind(t *testing.T) {
	for _, k := range []string{"../secrets", "whatever", "menu_photo"} {
		res := newSvc().Presign(context.Background(), uuid.NewString(), PresignReq{Kind: k, ContentType: "image/png"})
		if res.IsOk() || res.Failure().Code.Identity != CodeUnknownKind.Identity {
			t.Fatalf("kind %q: want unknown-kind, got %+v", k, res.Failure())
		}
	}
}

func TestPresign_RequiresKind(t *testing.T) {
	res := newSvc().Presign(context.Background(), uuid.NewString(), PresignReq{ContentType: "image/png"})
	if res.IsOk() || res.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("want validation on missing kind, got %+v", res.Failure())
	}
}

// TestPresign_EnforcesSizeCap: a declared size over the kind's advisory cap is rejected up front.
func TestPresign_EnforcesSizeCap(t *testing.T) {
	over := int64(5 << 20) // 5 MiB — over the 4 MiB logo cap
	res := newSvc().Presign(context.Background(), uuid.NewString(), PresignReq{
		Kind: "logo", ContentType: "image/png", SizeBytes: over,
	})
	if res.IsOk() || res.Failure().Code.Identity != CodeTooLarge.Identity {
		t.Fatalf("want too-large, got %+v", res.Failure())
	}
	// a size within the cap (or unspecified) passes
	ok := newSvc().Presign(context.Background(), uuid.NewString(), PresignReq{
		Kind: "logo", ContentType: "image/png", SizeBytes: 1 << 20,
	})
	if !ok.IsOk() {
		t.Fatalf("a within-cap size should pass, got %+v", ok.Failure())
	}
}

// TestPresign_PlatformScopeWhenNoBusiness: an authenticated audience with no business (empty scope)
// gets a neutral "platform" key prefix — not a failure, and never another tenant's prefix.
func TestPresign_PlatformScopeWhenNoBusiness(t *testing.T) {
	res := newSvc().Presign(context.Background(), "", PresignReq{Kind: "avatar", ContentType: "image/png"})
	if !res.IsOk() {
		t.Fatalf("empty scope should presign under a platform prefix, got %+v", res.Failure())
	}
	if !strings.Contains(res.Value().ObjectRef, "/platform/") {
		t.Fatalf("business-less upload should sit under the platform prefix, got %q", res.Value().ObjectRef)
	}
}

// TestPresign_UniqueKeys: two presigns for the same business/kind must not collide (random suffix).
func TestPresign_UniqueKeys(t *testing.T) {
	biz := uuid.NewString()
	svc := newSvc()
	a := svc.Presign(context.Background(), biz, PresignReq{Kind: "aisnap", ContentType: "image/jpeg"})
	b := svc.Presign(context.Background(), biz, PresignReq{Kind: "aisnap", ContentType: "image/jpeg"})
	if a.Value().ObjectRef == b.Value().ObjectRef {
		t.Fatalf("two presigns collided on the same key: %q", a.Value().ObjectRef)
	}
}

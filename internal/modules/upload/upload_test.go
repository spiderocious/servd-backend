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
	res := newSvc().Presign(context.Background(), biz, PresignReq{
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
	res := newSvc().Presign(context.Background(), uuid.New(), PresignReq{Kind: "aisnap", ContentType: "application/pdf"})
	if res.IsOk() || res.Failure().Code.Identity != CodeBadType.Identity {
		t.Fatalf("want bad-content-type, got %+v", res.Failure())
	}
}

func TestPresign_RequiresContentType(t *testing.T) {
	res := newSvc().Presign(context.Background(), uuid.New(), PresignReq{Kind: "aisnap"})
	if res.IsOk() || res.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("want validation, got %+v", res.Failure())
	}
}

// TestPresign_RejectsPathTraversalKind: the kind becomes a path segment, so it must reject anything
// that could escape the prefix.
func TestPresign_RejectsPathTraversalKind(t *testing.T) {
	res := newSvc().Presign(context.Background(), uuid.New(), PresignReq{Kind: "../secrets", ContentType: "image/png"})
	if res.IsOk() || res.Failure().Code.Identity != CodeValidation.Identity {
		t.Fatalf("want validation on a traversal kind, got %+v", res.Failure())
	}
}

// TestPresign_UniqueKeys: two presigns for the same business/kind must not collide (random suffix).
func TestPresign_UniqueKeys(t *testing.T) {
	biz := uuid.New()
	svc := newSvc()
	a := svc.Presign(context.Background(), biz, PresignReq{Kind: "aisnap", ContentType: "image/jpeg"})
	b := svc.Presign(context.Background(), biz, PresignReq{Kind: "aisnap", ContentType: "image/jpeg"})
	if a.Value().ObjectRef == b.Value().ObjectRef {
		t.Fatalf("two presigns collided on the same key: %q", a.Value().ObjectRef)
	}
}

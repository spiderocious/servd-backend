package providers

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"
)

func r2log() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// a complete config (R2 endpoint derived from AccountID).
func completeR2() R2Config {
	return R2Config{
		AccountID:       "acct123",
		AccessKeyID:     "ak",
		SecretAccessKey: "sk",
		Bucket:          "servd-uploads",
		PublicBaseURL:   "https://cdn.getservd.io",
	}
}

func TestNewR2Storage_RegistersOnlyWhenComplete(t *testing.T) {
	if _, ok := NewR2Storage(completeR2(), r2log()); !ok {
		t.Fatal("a complete config should register")
	}

	// Each required key missing in turn ⇒ (nil, false) so the caller skips registration (mock stays).
	cases := map[string]func(*R2Config){
		"no access key": func(c *R2Config) { c.AccessKeyID = "" },
		"no secret":     func(c *R2Config) { c.SecretAccessKey = "" },
		"no bucket":     func(c *R2Config) { c.Bucket = "" },
		"no public url": func(c *R2Config) { c.PublicBaseURL = "" },
		// no explicit endpoint AND no account id → cannot resolve where to sign
		"no endpoint source": func(c *R2Config) { c.AccountID = ""; c.Endpoint = "" },
	}
	for name, mut := range cases {
		c := completeR2()
		mut(&c)
		impl, ok := NewR2Storage(c, r2log())
		if ok || impl != nil {
			t.Fatalf("%s: expected (nil,false), got (%v,%v)", name, impl, ok)
		}
	}

	// An explicit endpoint with NO account id is still complete (the S3/MinIO override path).
	c := completeR2()
	c.AccountID = ""
	c.Endpoint = "https://minio.local:9000"
	if _, ok := NewR2Storage(c, r2log()); !ok {
		t.Fatal("an explicit endpoint should satisfy the endpoint requirement without an account id")
	}

	// Whitespace-only required values are treated as empty (trimmed) ⇒ not registered.
	c = completeR2()
	c.Bucket = "   "
	if _, ok := NewR2Storage(c, r2log()); ok {
		t.Fatal("a whitespace-only bucket should be treated as empty")
	}
}

func TestR2Storage_PresignUpload_ShapeAndKey(t *testing.T) {
	cfg := completeR2()
	cfg.PresignTTL = 7 * time.Minute
	r2, ok := NewR2Storage(cfg, r2log())
	if !ok {
		t.Fatal("complete config should register")
	}
	if r2.Name() != "r2" {
		t.Fatalf("Name() = %q, want r2", r2.Name())
	}

	target, err := r2.PresignUpload(context.Background(), UploadRequest{
		BusinessID: "biz-42", Kind: "menu-photo", ContentType: "image/jpeg", Ext: "jpg",
	})
	if err != nil {
		t.Fatalf("presign: %v", err)
	}

	// Method + Content-Type header (the signed request pins Content-Type; the client must echo it).
	if target.Method != "PUT" {
		t.Fatalf("Method = %q, want PUT", target.Method)
	}
	if target.Headers["Content-Type"] != "image/jpeg" {
		t.Fatalf("Content-Type header = %q, want image/jpeg", target.Headers["Content-Type"])
	}

	// ObjectRef key shape: <kind>/<businessId>/<hex>.<ext>, tenant-scoped + extension-carrying.
	if !strings.HasPrefix(target.ObjectRef, "menu-photo/biz-42/") || !strings.HasSuffix(target.ObjectRef, ".jpg") {
		t.Fatalf("ObjectRef shape wrong: %q", target.ObjectRef)
	}

	// PublicURL is the publicBase + "/" + key (no trailing slash on the base).
	if target.PublicURL != "https://cdn.getservd.io/"+target.ObjectRef {
		t.Fatalf("PublicURL = %q, want base+/+key", target.PublicURL)
	}

	// ExpiresIn reflects the configured TTL (non-zero).
	if target.ExpiresIn != int((7 * time.Minute).Seconds()) {
		t.Fatalf("ExpiresIn = %d, want %d", target.ExpiresIn, int((7 * time.Minute).Seconds()))
	}

	// The UploadURL is a presigned S3 URL: it must carry the SigV4 query params + hit the bucket host.
	u, perr := url.Parse(target.UploadURL)
	if perr != nil {
		t.Fatalf("UploadURL not a URL: %v", perr)
	}
	if u.Scheme != "https" {
		t.Fatalf("UploadURL scheme = %q, want https", u.Scheme)
	}
	if !strings.Contains(u.Host, "acct123.r2.cloudflarestorage.com") {
		t.Fatalf("UploadURL host should be the derived R2 endpoint, got %q", u.Host)
	}
	q := u.Query()
	for _, p := range []string{"X-Amz-Algorithm", "X-Amz-Credential", "X-Amz-Signature", "X-Amz-Expires"} {
		if q.Get(p) == "" {
			t.Fatalf("presigned URL missing %s: %s", p, target.UploadURL)
		}
	}
}

// Defaults: empty kind/ext/business fall back exactly as the mock does, so the key is always valid.
func TestR2Storage_PresignUpload_Defaults(t *testing.T) {
	r2, _ := NewR2Storage(completeR2(), r2log())
	target, err := r2.PresignUpload(context.Background(), UploadRequest{ContentType: "image/png"})
	if err != nil {
		t.Fatalf("presign: %v", err)
	}
	if !strings.HasPrefix(target.ObjectRef, "upload/anon/") || !strings.HasSuffix(target.ObjectRef, ".bin") {
		t.Fatalf("defaulted key shape wrong: %q", target.ObjectRef)
	}
	if target.ExpiresIn != int(defaultR2PresignTTL.Seconds()) {
		t.Fatalf("default TTL not applied: ExpiresIn=%d", target.ExpiresIn)
	}
}

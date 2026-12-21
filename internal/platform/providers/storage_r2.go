package providers

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"servd/backend/internal/platform/logging"
)

// R2Storage presigns direct-to-bucket uploads against any S3-compatible object store (Cloudflare R2
// today; AWS S3 / MinIO by config). Bytes never pass through the API — we mint a presigned PUT URL
// and return the stable public URL the object will have. Registered only when its config is complete;
// otherwise the registry keeps "mock" as the storage impl (RFC §4a). R2 exposes an S3-compatible API,
// so we use the AWS SDK for Go v2 — the same impl, pointed at a different endpoint + credentials, also
// talks to AWS S3, so "swap to S3 later" is a config change, not code.
type R2Storage struct {
	client     *s3.Client // kept for server-side PutObject (report-export PDFs)
	presign    *s3.PresignClient
	bucket     string
	publicBase string        // e.g. https://cdn.getservd.io (R2 public bucket / custom domain), no trailing slash
	expiry     time.Duration // presign TTL, default 10m
	log        *slog.Logger
}

// R2Config carries the R2/S3 credentials + bucket. All values are env-only; an empty REQUIRED key
// means "don't register this provider" (the registry stays on mock). Endpoint is optional — empty
// derives the R2 endpoint from AccountID; set it to point at AWS S3 / MinIO instead.
type R2Config struct {
	AccountID       string        // Cloudflare account id → endpoint https://<acct>.r2.cloudflarestorage.com
	AccessKeyID     string        // R2 token's access key id
	SecretAccessKey string        // R2 token's secret
	Bucket          string        // the bucket name, e.g. servd-uploads
	PublicBaseURL   string        // where objects are publicly readable (public bucket / custom domain)
	Endpoint        string        // optional override (S3/MinIO); empty → derived from AccountID (R2)
	PresignTTL      time.Duration // optional; default 10m
}

const defaultR2PresignTTL = 10 * time.Minute

// NewR2Storage returns (impl, true) when the config is COMPLETE and (nil, false) otherwise, so the
// caller skips registration — mirroring NewPayshiga/NewPaystack. "Complete" means: credentials
// (access key + secret), a bucket, a public base URL, and SOME way to resolve the endpoint (an
// explicit Endpoint, or an AccountID to derive the R2 endpoint from). A partial config can never
// break boot or the upload route — it just leaves "mock" active.
func NewR2Storage(c R2Config, log *slog.Logger) (*R2Storage, bool) {
	accessKey := strings.TrimSpace(c.AccessKeyID)
	secret := strings.TrimSpace(c.SecretAccessKey)
	bucket := strings.TrimSpace(c.Bucket)
	publicBase := strings.TrimRight(strings.TrimSpace(c.PublicBaseURL), "/")
	accountID := strings.TrimSpace(c.AccountID)
	endpoint := strings.TrimSpace(c.Endpoint)

	// Required: credentials, bucket, public read base, and a resolvable endpoint.
	if accessKey == "" || secret == "" || bucket == "" || publicBase == "" {
		return nil, false
	}
	if endpoint == "" {
		if accountID == "" {
			return nil, false // no explicit endpoint AND no account id → cannot resolve where to sign
		}
		endpoint = fmt.Sprintf("https://%s.r2.cloudflarestorage.com", accountID)
	}

	// SDK v2 config: static R2 credentials, region "auto" (R2 ignores region; "auto" is conventional).
	// The base endpoint is pinned to the R2 (or S3/MinIO) host, so the presign client signs against it.
	cfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(accessKey, secret, "")),
		awsconfig.WithRegion("auto"),
	)
	if err != nil {
		if log != nil {
			log.Warn("r2 storage not registered: aws config load failed", "err", err.Error())
		}
		return nil, false
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
	})

	ttl := c.PresignTTL
	if ttl <= 0 {
		ttl = defaultR2PresignTTL
	}
	return &R2Storage{
		client:     client,
		presign:    s3.NewPresignClient(client),
		bucket:     bucket,
		publicBase: publicBase,
		expiry:     ttl,
		log:        log,
	}, true
}

func (r *R2Storage) Name() string { return "r2" }

// PresignUpload mints a presigned S3-compatible PUT URL for a new object and returns the stable public
// URL the object will have afterwards. The object key matches the mock's shape exactly —
// <kind>/<businessId>/<randHex>.<ext> — so keys stay tenant-scoped and collision-free. The signed
// request pins Content-Type, so the client MUST echo the returned Content-Type header on its PUT (it
// already does). Bytes never pass through the API.
func (r *R2Storage) PresignUpload(ctx context.Context, req UploadRequest) (UploadTarget, error) {
	kind := req.Kind
	if kind == "" {
		kind = "upload"
	}
	ext := strings.TrimPrefix(req.Ext, ".")
	if ext == "" {
		ext = "bin"
	}
	biz := req.BusinessID
	if biz == "" {
		biz = "anon"
	}
	key := fmt.Sprintf("%s/%s/%s.%s", kind, biz, randHex(12), ext)

	in := &s3.PutObjectInput{
		Bucket: aws.String(r.bucket),
		Key:    aws.String(key),
	}
	if req.ContentType != "" {
		in.ContentType = aws.String(req.ContentType)
	}
	signed, err := r.presign.PresignPutObject(ctx, in, func(o *s3.PresignOptions) {
		o.Expires = r.expiry
	})
	if err != nil {
		return UploadTarget{}, fmt.Errorf("presign put: %w", err)
	}

	logging.FromContext(ctx, r.log).Info("r2 storage presign", "key", key, "contentType", req.ContentType)
	return UploadTarget{
		UploadURL: signed.URL,
		Method:    "PUT",
		Headers:   map[string]string{"Content-Type": req.ContentType},
		ObjectRef: key,
		PublicURL: r.publicBase + "/" + key,
		ExpiresIn: int(r.expiry.Seconds()),
	}, nil
}

// PutObject uploads server-produced bytes directly to the bucket under `ref` (used by the report-export
// worker for rendered PDFs). Unlike PresignUpload, the bytes DO pass through the process here — that is
// intended: the PDF is generated server-side, so there is no client to presign for.
func (r *R2Storage) PutObject(ctx context.Context, ref, contentType string, body []byte) error {
	in := &s3.PutObjectInput{
		Bucket: aws.String(r.bucket),
		Key:    aws.String(ref),
		Body:   bytes.NewReader(body),
	}
	if contentType != "" {
		in.ContentType = aws.String(contentType)
	}
	if _, err := r.client.PutObject(ctx, in); err != nil {
		return fmt.Errorf("r2 put object: %w", err)
	}
	logging.FromContext(ctx, r.log).Info("r2 storage put", "key", ref, "contentType", contentType, "bytes", len(body))
	return nil
}

// PresignDownload mints a short-lived GET URL for an existing object (the owner's report download link).
func (r *R2Storage) PresignDownload(ctx context.Context, ref string, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = r.expiry
	}
	signed, err := r.presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(r.bucket),
		Key:    aws.String(ref),
	}, func(o *s3.PresignOptions) { o.Expires = ttl })
	if err != nil {
		return "", fmt.Errorf("presign get: %w", err)
	}
	return signed.URL, nil
}

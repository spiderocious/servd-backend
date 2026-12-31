// Package config loads runtime settings from the environment at boot.
//
// Scope for this slice: env-backed only. The RFC's DB-backed, hot-reloaded config store
// (§4e) comes later with Postgres; this is the minimal seed so nothing is stringly-typed in
// business code. The app NEVER starts a database — it only ever CONNECTS to one named by
// MONGO_URI, which may be any form the Mongo driver accepts (mongodb://, mongodb+srv://,
// a replica set, Atlas, with or without TLS). A missing MONGO_URI is a hard boot failure:
// there is deliberately no localhost fallback that could point at the wrong database.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Env          string // "development" | "staging" | "production"
	ProcessRole  string // "api" | "worker" (RFC §2c); this slice runs "api"
	Port         string // Brimble assigns $PORT; bind 0.0.0.0:$PORT. Do NOT hardcode in prod.
	MongoURI     string // REQUIRED. Any driver-accepted URI form.
	MongoDB      string // database name to use within that server
	RedisURL     string // REQUIRED. redis:// or rediss:// (TLS). Used for rate limiting.
	DatabaseURL  string // REQUIRED. Postgres DSN (postgres://… or postgresql://…). Source of truth.
	AllowOrigins []string
	Locale       string
	// Rate limiting (RFC §12f.i) — per-IP fixed window on the public endpoint.
	RateLimitMax    int
	RateLimitWindow time.Duration
	// Auth rate limiting (FLAG-10) — a SEPARATE per-IP window for the whole /auth/* surface (otp,
	// signup, login, refresh share it). Split out from the global limiter so the auth budget can be
	// loosened for e2e/CI/dev without also widening every other public endpoint. Defaults track the
	// global limiter in production; outside production the default is deliberately generous so a
	// contributor manually testing signup+login, or an e2e suite, doesn't self-lock for 10 minutes.
	// Override explicitly with AUTH_RATE_LIMIT_MAX / AUTH_RATE_LIMIT_WINDOW in any environment.
	AuthRateLimitMax    int
	AuthRateLimitWindow time.Duration
	// TrustedProxyCount is how many trusted reverse-proxy hops sit in front of the app (Brimble's
	// edge). The client IP used for rate limiting is read from X-Forwarded-For counting THIS MANY
	// entries from the RIGHT (the rightmost entry is the nearest trusted proxy, the client is to its
	// left). A spoofed XFF a client prepends can't shift the window key, closing the per-IP bypass
	// (F-SEC-RL). 0 means trust no proxy header — use the socket peer (safe default off a proxy).
	TrustedProxyCount int
	// Timeouts
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	ShutdownTimeout time.Duration
	MongoTimeout    time.Duration
	RedisTimeout    time.Duration
	PostgresTimeout time.Duration
	// Postgres pool sizing. Kept modest + PgBouncer-transaction-mode-safe (no reliance on
	// session-pinned server state). Tune via env when a pooler/bigger instance lands.
	PGMaxConns int32
	PGMinConns int32
	// Mail / notifications (outbound email for demo bookings).
	Mail MailConfig
	// Auth (RFC §5). JWTSecret signs HS256 access tokens — a real secret, required in production
	// (no silent fallback that would let forged tokens validate). AccessTTL/RefreshTTL are the
	// token lifetimes.
	JWTSecret  string
	AccessTTL  time.Duration
	RefreshTTL time.Duration
	// Currency is the platform default currency a new business is created with (NGN today;
	// multi-currency by design, RFC §3b).
	Currency string
	// GuestBaseURL is the public host a table QR points at: the printed short-link is
	// <GuestBaseURL>/m/<code> (RFC §10h, ui-detail §4.5). Defaults to the marketing site host, which
	// server-redirects /m/<code> to the guest app (buy.getservd.io/<code>) so link previews resolve
	// and the on-table URL stays as short as possible. No `/t/` segment, no token prefix.
	GuestBaseURL string
	// AdminBootstrapEmail/Name upsert an initial super_admin operator at boot (RFC §7a.i), so the
	// admin console is reachable on a fresh deploy. Email is env-only (never committed); empty means
	// no bootstrap (an existing operator must already be seeded some other way).
	AdminBootstrapEmail string
	AdminBootstrapName  string
	// DevOTP, when true, makes every OTP challenge issue the SAME fixed code (DefaultOTP) instead of
	// a random one — so a contributor or QA can log in without a real mail/SMS provider wired. It is a
	// deliberate backdoor, honored in ANY environment (production included) whenever the env var asks
	// for it. From USE_DEFAULT_OTP (bool). Off by default — keep it off on any real deploy.
	DevOTP bool
	// DefaultOTP is the fixed code used when DevOTP is on. From DEFAULT_OTP; must be exactly 6 digits
	// (an invalid value is ignored downstream → random codes). Defaults to "000000".
	DefaultOTP string
	// Payment holds the real payment-provider credentials. A provider with an empty key is NOT
	// registered (the mock stays the active provider), so a deploy without keys runs safely on the
	// mock. Keys live in env / the Brimble dashboard only — never a tracked file, never logged.
	Payment PaymentConfig

	// Storage holds the real file-storage (R2/S3) credentials. Same rule as Payment: an incomplete
	// R2 config is NOT registered, so the backend stays on the "mock" storage impl and boots clean.
	// Keys live in env / the Brimble dashboard only — never a tracked file, never logged.
	Storage StorageConfig

	// AI holds the real AI-provider (Anthropic) credentials + the retry budget. Same rule: an empty
	// ANTHROPIC_API_KEY ⇒ anthropic NOT registered ⇒ "mock" stays active and boot is clean. The key
	// lives in env / the Brimble dashboard only — never a tracked file, never logged.
	AI AIConfig

	// AuthRedirectAllowedOrigins is the allow-list of app ORIGINS (scheme://host[:port]) the cross-app
	// login handoff (sprint 011) may mint an auth code for. The mint step rejects any redirect_uri whose
	// origin is NOT in this set BEFORE minting — the classic open-redirect / token-exfil guard. From
	// AUTH_REDIRECT_ALLOWED_ORIGINS (comma-separated). NOT a secret (public app origins), but it is a
	// security control: an EMPTY list fails closed (every authorize request is rejected), so a deploy
	// that forgets to set it cannot silently reflect arbitrary redirects.
	AuthRedirectAllowedOrigins []string

	// Wallet holds the settlement tuning (sprint 015). Not secret; env-tunable so the card clearing
	// window can be matched to the live processor's settlement cycle without a code change.
	Wallet WalletConfig
}

// WalletConfig configures the wallet settlement sweep (sprint 015 §8). CardClearingWindow is how long a
// card sale's net sits in `pending` before the worker clears it to `available` (default 24h = T+1).
// From WALLET_CARD_CLEARING_WINDOW. Transfer + cash never enter pending, so they have no window here.
type WalletConfig struct {
	CardClearingWindow time.Duration
}

// AIConfig configures the AI capability (sprint-008 RFC-002). AI work goes through AIService → the
// configured provider ("anthropic" | "mock"). All values env-only; an empty AnthropicAPIKey means
// "don't register anthropic". MaxAttempts is the hard-validation/transport retry budget before a job
// fails (default 3). The active selection lives in the DB config store (provider.ai).
type AIConfig struct {
	Provider         string // "anthropic" | "mock" (informational; the DB config store is authoritative)
	AnthropicAPIKey  string
	AnthropicModel   string // optional; empty = backend default (a current vision-capable Claude)
	AnthropicBaseURL string // optional override
	MaxAttempts      int    // default 3
}

// StorageConfig configures the real file-storage provider (Cloudflare R2 behind BlobStorage, via the
// S3-compatible AWS SDK — so swapping to AWS S3 / MinIO later is config, not code). All values are
// env-only. An incomplete config means "don't register r2": the registry keeps "mock" active. The
// active selection itself lives in the DB config store (provider.storage); env is only the key source.
type StorageConfig struct {
	Provider        string // "r2" | "mock" (informational; the DB config store is authoritative)
	R2AccountID     string // Cloudflare account id → endpoint <id>.r2.cloudflarestorage.com
	R2AccessKeyID   string
	R2SecretKey     string
	R2Bucket        string
	R2PublicBaseURL string
	R2Endpoint      string // optional override for S3/MinIO; empty = derive the R2 endpoint from R2AccountID
}

// PaymentConfig configures the real payment providers (RFC §6a: Payshiga-first, Paystack alternate).
// All values are env-only. An empty key for a provider means "don't register it". Base URLs default
// to the public hosts; webhook secrets default to the respective API/secret key (classic signing).
type PaymentConfig struct {
	PayshigaAPIKey        string
	PayshigaBaseURL       string
	PayshigaWebhookSecret string
	PaystackSecretKey     string
	PaystackBaseURL       string
	PaystackWebhookSecret string
	// Bachs is a third provider (hosted checkout + product catalog). APIKey decides the environment
	// by prefix: sk_sandbox_ → sandbox, sk_live_ → production, so BaseURL normally stays empty. The
	// env var is BACHS_KEY (BACHS_API_KEY is accepted as an alias). WebhookSecret is the per-endpoint
	// whsec_ signing secret from the Bachs dashboard (distinct from the API key — Bachs V2 signatures
	// are HMAC-SHA256 over "{timestamp}.{rawbody}", not keyed with the API key). ProductID is the one
	// dashboard product a per-order checkout prices dynamically (Servd stays the price authority); an
	// empty key OR an empty product id means "don't register Bachs".
	BachsAPIKey        string
	BachsBaseURL       string
	BachsWebhookSecret string
	BachsProductID     string
	// CallbackURL is where a hosted checkout redirects the payer after paying (both providers). The
	// guest app's "payment done" screen; settlement itself is poll/webhook-driven, not this redirect.
	CallbackURL string
}

// MailConfig configures outbound email. The provider is pluggable (RFC SoC): "resend" uses the
// Resend API; "noop" (or a missing key) logs instead of sending, so dev and boot never depend on
// an external mail service. The API key is read from env and never logged or committed.
type MailConfig struct {
	Provider       string   // "resend" | "noop"
	ResendAPIKey   string   // required when Provider=resend; empty forces noop
	From           string   // "Servd <no-reply@getservd.io>" — must be a VERIFIED Resend sender
	TeamRecipients []string // team inbox(es), comma-separated in env
	ReplyTo        string   // optional override for the customer email's Reply-To
	AssetBase      string   // public https host for email PNGs (…/email)
	SiteURL        string   // https://getservd.io — the marketing site (help, privacy, pricing)
	// CaptureDir, when set (MAIL_CAPTURE_DIR), selects a dev/test "capture" email provider that writes
	// every rendered email to this directory instead of sending it — for local email QA. Never set in
	// production; empty keeps the normal resend/noop path.
	CaptureDir string
	// Per-app base URLs (hosting/domains.md). Email links MUST target the app they belong to, not the
	// marketing site: an owner "Go to dashboard" is owner.getservd.io, not getservd.io/owner. Auth /
	// invite links go through AccountsURL (the login front door + cross-app handoff). Defaults are the
	// production subdomains; override per environment via env.
	OwnerURL    string // https://owner.getservd.io
	AccountsURL string // https://accounts.getservd.io (login/signup + handoff)
	AdminURL    string // https://admin.getservd.io
	WaiterURL   string // https://waiter.getservd.io
	KitchenURL  string // https://kitchen.getservd.io
	PartnerURL  string // https://partner.getservd.io
	GuestURL    string // https://buy.getservd.io (QR storefront)
}

// AppURL returns the base URL for an app by its slug ("owner","accounts","admin","waiter","kitchen",
// "partner","guest"). Unknown slugs fall back to AccountsURL (the safe login front door), never the
// marketing site — so a link is always to an app, never a 404 on getservd.io.
func (m MailConfig) AppURL(app string) string {
	switch app {
	case "owner":
		return m.OwnerURL
	case "admin":
		return m.AdminURL
	case "waiter":
		return m.WaiterURL
	case "kitchen":
		return m.KitchenURL
	case "partner":
		return m.PartnerURL
	case "guest":
		return m.GuestURL
	case "accounts":
		return m.AccountsURL
	default:
		return m.AccountsURL
	}
}

// Enabled reports whether a real provider is configured. When false, the app wires the noop
// sender so bookings still succeed without sending anything.
func (m MailConfig) Enabled() bool {
	return m.Provider == "resend" && strings.TrimSpace(m.ResendAPIKey) != ""
}

// Load reads config from env and validates the non-negotiables. It returns an error (never
// panics) so the caller logs it cleanly and exits non-zero (fails the deploy on Brimble).
func Load() (Config, error) {
	c := Config{
		Env:             getenv("APP_ENV", "development"),
		ProcessRole:     getenv("PROCESS_ROLE", "api"),
		Port:            getenv("PORT", "8080"),
		MongoURI:        os.Getenv("MONGO_URI"),
		MongoDB:         getenv("MONGO_DB", "servd"),
		RedisURL:        os.Getenv("REDIS_URL"),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		Locale:          getenv("DEFAULT_LOCALE", "en-NG"),
		AllowOrigins:    splitCSV(getenv("CORS_ALLOW_ORIGINS", "")),
		RateLimitMax:    intenv("RATE_LIMIT_MAX", 5),
		RateLimitWindow: dur("RATE_LIMIT_WINDOW", 10*time.Minute),
		// Auth limiter (FLAG-10): -1 sentinels mean "not explicitly set" — resolved below against Env
		// so production stays tight (tracks the global limiter) while dev/CI get a generous default.
		AuthRateLimitMax:    intenv("AUTH_RATE_LIMIT_MAX", -1),
		AuthRateLimitWindow: dur("AUTH_RATE_LIMIT_WINDOW", -1),
		// Default 1: Brimble's edge is the single trusted proxy in front of the app in production.
		// Set TRUSTED_PROXY_COUNT=0 to trust no header (direct bind / local dev behind nothing).
		TrustedProxyCount:   intenv("TRUSTED_PROXY_COUNT", 1),
		ReadTimeout:         dur("HTTP_READ_TIMEOUT", 15*time.Second),
		WriteTimeout:        dur("HTTP_WRITE_TIMEOUT", 15*time.Second),
		ShutdownTimeout:     dur("HTTP_SHUTDOWN_TIMEOUT", 10*time.Second),
		MongoTimeout:        dur("MONGO_TIMEOUT", 10*time.Second),
		RedisTimeout:        dur("REDIS_TIMEOUT", 5*time.Second),
		PostgresTimeout:     dur("POSTGRES_TIMEOUT", 10*time.Second),
		PGMaxConns:          int32(intenv("PG_MAX_CONNS", 10)),
		PGMinConns:          int32(intenv("PG_MIN_CONNS", 2)),
		JWTSecret:           strings.TrimSpace(os.Getenv("JWT_SECRET")),
		AccessTTL:           dur("JWT_ACCESS_TTL", 15*time.Minute),
		RefreshTTL:          dur("JWT_REFRESH_TTL", 30*24*time.Hour),
		Currency:            getenv("DEFAULT_CURRENCY", "NGN"),
		GuestBaseURL:        getenv("GUEST_BASE_URL", getenv("MAIL_SITE_URL", "https://getservd.io")),
		AdminBootstrapEmail: strings.TrimSpace(os.Getenv("ADMIN_BOOTSTRAP_EMAIL")),
		AdminBootstrapName:  getenv("ADMIN_BOOTSTRAP_NAME", "Servd Admin"),
		DevOTP:              boolenv("USE_DEFAULT_OTP", false),
		DefaultOTP:          getenv("DEFAULT_OTP", "000000"),
		// Sprint 011 cross-app handoff: the allow-listed app origins an auth code may redirect to.
		// splitCSV trims + drops blanks, so an unset var yields an empty slice ⇒ fail closed.
		AuthRedirectAllowedOrigins: splitCSV(os.Getenv("AUTH_REDIRECT_ALLOWED_ORIGINS")),
		Mail: MailConfig{
			Provider:       getenv("MAIL_PROVIDER", "resend"),
			ResendAPIKey:   strings.TrimSpace(os.Getenv("RESEND_API_KEY")),
			From:           getenv("MAIL_FROM", "Servd <no-reply@getservd.io>"),
			TeamRecipients: splitCSV(os.Getenv("MAIL_TEAM_RECIPIENTS")),
			ReplyTo:        strings.TrimSpace(os.Getenv("MAIL_REPLY_TO")),
			// Email images are hosted on the frontend (landing-page public/email), served at
			// https://getservd.io/email. Override per environment if the host changes.
			AssetBase:  getenv("MAIL_ASSET_BASE", "https://getservd.io/email"),
			SiteURL:    getenv("MAIL_SITE_URL", "https://getservd.io"),
			CaptureDir: strings.TrimSpace(os.Getenv("MAIL_CAPTURE_DIR")),
			// Per-app link targets (hosting/domains.md). Defaults are the live production subdomains.
			OwnerURL:    strings.TrimRight(getenv("OWNER_BASE_URL", "https://owner.getservd.io"), "/"),
			AccountsURL: strings.TrimRight(getenv("ACCOUNTS_BASE_URL", "https://accounts.getservd.io"), "/"),
			AdminURL:    strings.TrimRight(getenv("ADMIN_BASE_URL", "https://admin.getservd.io"), "/"),
			WaiterURL:   strings.TrimRight(getenv("WAITER_BASE_URL", "https://waiter.getservd.io"), "/"),
			KitchenURL:  strings.TrimRight(getenv("KITCHEN_BASE_URL", "https://kitchen.getservd.io"), "/"),
			PartnerURL:  strings.TrimRight(getenv("PARTNER_BASE_URL", "https://partner.getservd.io"), "/"),
			GuestURL:    strings.TrimRight(getenv("GUEST_BASE_URL", "https://buy.getservd.io"), "/"),
		},
		Payment: PaymentConfig{
			PayshigaAPIKey:        strings.TrimSpace(os.Getenv("PAYSHIGA_API_KEY")),
			PayshigaBaseURL:       strings.TrimSpace(os.Getenv("PAYSHIGA_BASE_URL")),
			PayshigaWebhookSecret: strings.TrimSpace(os.Getenv("PAYSHIGA_WEBHOOK_SECRET")),
			PaystackSecretKey:     strings.TrimSpace(os.Getenv("PAYSTACK_SECRET_KEY")),
			PaystackBaseURL:       strings.TrimSpace(os.Getenv("PAYSTACK_BASE_URL")),
			PaystackWebhookSecret: strings.TrimSpace(os.Getenv("PAYSTACK_WEBHOOK_SECRET")),
			BachsAPIKey:           firstNonEmpty(os.Getenv("BACHS_KEY"), os.Getenv("BACHS_API_KEY")),
			BachsBaseURL:          strings.TrimSpace(os.Getenv("BACHS_BASE_URL")),
			BachsWebhookSecret:    strings.TrimSpace(os.Getenv("BACHS_WEBHOOK_SECRET")),
			BachsProductID:        strings.TrimSpace(os.Getenv("BACHS_PRODUCT_ID")),
			CallbackURL:           strings.TrimSpace(os.Getenv("PAYMENT_CALLBACK_URL")),
		},
		Storage: StorageConfig{
			Provider:        getenv("STORAGE_PROVIDER", "mock"),
			R2AccountID:     strings.TrimSpace(os.Getenv("R2_ACCOUNT_ID")),
			R2AccessKeyID:   strings.TrimSpace(os.Getenv("R2_ACCESS_KEY_ID")),
			R2SecretKey:     strings.TrimSpace(os.Getenv("R2_SECRET_ACCESS_KEY")),
			R2Bucket:        strings.TrimSpace(os.Getenv("R2_BUCKET")),
			R2PublicBaseURL: strings.TrimSpace(os.Getenv("R2_PUBLIC_BASE_URL")),
			R2Endpoint:      strings.TrimSpace(os.Getenv("R2_ENDPOINT")),
		},
		AI: AIConfig{
			Provider:         getenv("AI_PROVIDER", "mock"),
			AnthropicAPIKey:  strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")),
			AnthropicModel:   strings.TrimSpace(os.Getenv("ANTHROPIC_MODEL")),
			AnthropicBaseURL: strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL")),
			MaxAttempts:      intenv("AI_MAX_ATTEMPTS", 3),
		},
		Wallet: WalletConfig{
			CardClearingWindow: dur("WALLET_CARD_CLEARING_WINDOW", 24*time.Hour),
		},
	}

	// Resolve the auth limiter (FLAG-10). An explicit AUTH_RATE_LIMIT_* env wins in ANY environment.
	// Unset (-1): in production the auth limiter tracks the global per-IP window (tight, unchanged);
	// outside production it defaults generous (100 / 10m) so a developer testing signup+login a few
	// times, or an e2e suite, doesn't self-lock. This is a conscious, documented relaxation of the
	// production-tight 5/10m default for non-prod only — the window key is still per-IP.
	if c.AuthRateLimitMax < 0 {
		if c.IsProd() {
			c.AuthRateLimitMax = c.RateLimitMax
		} else {
			c.AuthRateLimitMax = 100
		}
	}
	if c.AuthRateLimitWindow < 0 {
		c.AuthRateLimitWindow = c.RateLimitWindow
	}

	// Dev-OTP is controlled purely by USE_DEFAULT_OTP, in any environment (production included).
	// An invalid DEFAULT_OTP (not exactly six digits) disables it rather than issuing a malformed code.
	if c.DevOTP && !isSixDigits(c.DefaultOTP) {
		c.DevOTP = false
	}

	// The one hard requirement — no silent fallback (safety guarantee).
	if strings.TrimSpace(c.MongoURI) == "" {
		return Config{}, fmt.Errorf("MONGO_URI is required and was not set (refusing to start without an explicit database target)")
	}
	if strings.TrimSpace(c.MongoDB) == "" {
		return Config{}, fmt.Errorf("MONGO_DB must not be empty")
	}
	// Redis is required at boot (rate limiting is always on). It is connect-only and never flushed.
	if strings.TrimSpace(c.RedisURL) == "" {
		return Config{}, fmt.Errorf("REDIS_URL is required and was not set (rate limiting depends on Redis)")
	}
	// Postgres is the source of truth for everything transactional. Required at boot (no fallback);
	// connect-only — the schema is owned by migrations, never created at runtime.
	if strings.TrimSpace(c.DatabaseURL) == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required and was not set (Postgres is the source of truth)")
	}
	// JWT secret: required in production (a forged token must never validate). In development we
	// allow a marked ephemeral secret so a fresh checkout boots — it rotates every restart, which
	// only invalidates dev tokens, never a security risk in prod (where this path is refused).
	if strings.TrimSpace(c.JWTSecret) == "" {
		if c.IsProd() {
			return Config{}, fmt.Errorf("JWT_SECRET is required in production (refusing to start with a guessable signing key)")
		}
		c.JWTSecret = "dev-only-ephemeral-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return c, nil
}

func (c Config) IsProd() bool { return c.Env == "production" }

func getenv(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

// firstNonEmpty returns the first trimmed-non-empty value — used where one setting is read from any
// of several env var names (e.g. BACHS_KEY with BACHS_API_KEY as an accepted alias).
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func intenv(k string, def int) int {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

func boolenv(k string, def bool) bool {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

// isSixDigits reports whether s is exactly six ASCII digits — a valid OTP shape. Mirrors the auth
// package's own check; kept local so config has no dependency on auth.
func isSixDigits(s string) bool {
	if len(s) != 6 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func dur(k string, def time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

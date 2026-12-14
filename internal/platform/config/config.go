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
	AllowOrigins []string
	Locale       string
	// Rate limiting (RFC §12f.i) — per-IP fixed window on the public endpoint.
	RateLimitMax    int
	RateLimitWindow time.Duration
	// Timeouts
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	ShutdownTimeout time.Duration
	MongoTimeout    time.Duration
	RedisTimeout    time.Duration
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
		Locale:          getenv("DEFAULT_LOCALE", "en-NG"),
		AllowOrigins:    splitCSV(getenv("CORS_ALLOW_ORIGINS", "")),
		RateLimitMax:    intenv("RATE_LIMIT_MAX", 5),
		RateLimitWindow: dur("RATE_LIMIT_WINDOW", 10*time.Minute),
		ReadTimeout:     dur("HTTP_READ_TIMEOUT", 15*time.Second),
		WriteTimeout:    dur("HTTP_WRITE_TIMEOUT", 15*time.Second),
		ShutdownTimeout: dur("HTTP_SHUTDOWN_TIMEOUT", 10*time.Second),
		MongoTimeout:    dur("MONGO_TIMEOUT", 10*time.Second),
		RedisTimeout:    dur("REDIS_TIMEOUT", 5*time.Second),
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
	return c, nil
}

func (c Config) IsProd() bool { return c.Env == "production" }

func getenv(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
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

func dur(k string, def time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

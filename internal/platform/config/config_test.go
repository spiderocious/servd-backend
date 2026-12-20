package config

import (
	"testing"
	"time"
)

// setMinEnv sets the hard-required env vars so Load() reaches the auth-limiter resolution without
// failing validation. JWT_SECRET is only required in production; callers that test prod set it too.
func setMinEnv(t *testing.T) {
	t.Helper()
	t.Setenv("MONGO_URI", "mongodb://localhost:27017")
	t.Setenv("REDIS_URL", "redis://localhost:6379")
	t.Setenv("DATABASE_URL", "postgres://localhost:5432/servd")
}

// TestAuthRateLimit_NonProdDefaultsGenerous is the FLAG-10 fix: outside production the auth limiter
// defaults to a generous per-IP budget so dev/CI signup+login flows don't self-lock, while the
// global limiter stays at its tight default.
func TestAuthRateLimit_NonProdDefaultsGenerous(t *testing.T) {
	setMinEnv(t)
	t.Setenv("APP_ENV", "development")
	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if c.RateLimitMax != 5 {
		t.Fatalf("global limiter default should stay 5, got %d", c.RateLimitMax)
	}
	if c.AuthRateLimitMax != 100 {
		t.Fatalf("non-prod auth limiter should default to 100, got %d", c.AuthRateLimitMax)
	}
	if c.AuthRateLimitWindow != 10*time.Minute {
		t.Fatalf("auth window should fall back to the global window, got %v", c.AuthRateLimitWindow)
	}
}

// TestAuthRateLimit_ProdTracksGlobal keeps production tight: the auth limiter equals the global one
// unless explicitly overridden.
func TestAuthRateLimit_ProdTracksGlobal(t *testing.T) {
	setMinEnv(t)
	t.Setenv("APP_ENV", "production")
	t.Setenv("JWT_SECRET", "a-real-production-secret")
	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if c.AuthRateLimitMax != c.RateLimitMax {
		t.Fatalf("prod auth limiter should track the global max (%d), got %d", c.RateLimitMax, c.AuthRateLimitMax)
	}
}

// TestAuthRateLimit_ExplicitOverrideWinsEverywhere: an explicit env wins even in production.
func TestAuthRateLimit_ExplicitOverrideWinsEverywhere(t *testing.T) {
	setMinEnv(t)
	t.Setenv("APP_ENV", "production")
	t.Setenv("JWT_SECRET", "a-real-production-secret")
	t.Setenv("AUTH_RATE_LIMIT_MAX", "20")
	t.Setenv("AUTH_RATE_LIMIT_WINDOW", "1m")
	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if c.AuthRateLimitMax != 20 {
		t.Fatalf("explicit AUTH_RATE_LIMIT_MAX should win in prod, got %d", c.AuthRateLimitMax)
	}
	if c.AuthRateLimitWindow != time.Minute {
		t.Fatalf("explicit AUTH_RATE_LIMIT_WINDOW should win, got %v", c.AuthRateLimitWindow)
	}
}

// TestDevOTP_OnInDev enables the fixed-OTP dev backdoor outside production.
func TestDevOTP_OnInDev(t *testing.T) {
	setMinEnv(t)
	t.Setenv("APP_ENV", "development")
	t.Setenv("USE_DEFAULT_OTP", "true")
	t.Setenv("DEFAULT_OTP", "123456")
	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !c.DevOTP || c.DefaultOTP != "123456" {
		t.Fatalf("dev OTP should be on with code 123456, got DevOTP=%v code=%q", c.DevOTP, c.DefaultOTP)
	}
}

// TestDevOTP_OnInProdWhenRequested: the fixed-OTP backdoor is no longer tied to APP_ENV — when
// USE_DEFAULT_OTP asks for it, it is honored in production too (pre-launch QA). The only remaining
// guard is the six-digit validity check below; keep USE_DEFAULT_OTP off on any real deploy.
func TestDevOTP_OnInProdWhenRequested(t *testing.T) {
	setMinEnv(t)
	t.Setenv("APP_ENV", "production")
	t.Setenv("JWT_SECRET", "a-real-production-secret")
	t.Setenv("USE_DEFAULT_OTP", "true")
	t.Setenv("DEFAULT_OTP", "123456")
	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !c.DevOTP || c.DefaultOTP != "123456" {
		t.Fatalf("dev OTP should be honored in production when requested, got DevOTP=%v code=%q", c.DevOTP, c.DefaultOTP)
	}
}

// TestDevOTP_InvalidCodeDisables ignores a malformed DEFAULT_OTP rather than issuing a bad code.
func TestDevOTP_InvalidCodeDisables(t *testing.T) {
	setMinEnv(t)
	t.Setenv("APP_ENV", "development")
	t.Setenv("USE_DEFAULT_OTP", "true")
	t.Setenv("DEFAULT_OTP", "12ab")
	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if c.DevOTP {
		t.Fatal("dev OTP should be disabled when DEFAULT_OTP isn't six digits")
	}
}

// TestDevOTP_DefaultsOff keeps the backdoor off unless explicitly enabled.
func TestDevOTP_DefaultsOff(t *testing.T) {
	setMinEnv(t)
	t.Setenv("APP_ENV", "development")
	c, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if c.DevOTP {
		t.Fatal("dev OTP should default off")
	}
	if c.DefaultOTP != "000000" {
		t.Fatalf("DefaultOTP should default to 000000, got %q", c.DefaultOTP)
	}
}

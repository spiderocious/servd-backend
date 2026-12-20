// Package ai is the AI capability's service layer (sprint-008 RFC-002 §3b/§3c). Callers use *Service,
// never a concrete AI provider: the service resolves the active provider from the registry, calls it,
// and HARD-VALIDATES the raw model output against a strict Go schema (the "zod" equivalent). On a
// provider error OR a validation failure it retries up to a fixed attempt budget (3 total); after the
// cap it returns ErrExhausted and NEVER returns invalid data. Validation + retry live here, once, so
// every provider (Anthropic, mock, OpenAI-later) is validated and retried identically.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"strings"
	"time"

	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/providers"
)

// defaultMaxAttempts is the total attempt budget per request (attempt 1 + up to 2 retries) — the
// product-owner "max 3 failures then fail" rule.
const defaultMaxAttempts = 3

// ErrExhausted is returned when all attempts failed (provider or validation). It carries the last
// failure reason so the caller can record it (e.g. a job's failureReason). It is NEVER returned
// alongside usable data — an exhausted request yields no dishes.
type ErrExhausted struct {
	Attempts int
	Last     error
}

func (e *ErrExhausted) Error() string {
	return fmt.Sprintf("ai: exhausted after %d attempts: %v", e.Attempts, e.Last)
}
func (e *ErrExhausted) Unwrap() error { return e.Last }

// aiRegistry is the narrow slice of the provider registry the service needs — resolve the active AI
// provider at call time. *providers.Registry satisfies it.
type aiRegistry interface {
	AI(ctx context.Context) (providers.AIProvider, error)
}

// Service owns validation + retry for every AI capability.
type Service struct {
	reg    aiRegistry
	log    *slog.Logger
	maxTry int
}

// NewService builds the AI service. maxTry ≤ 0 falls back to the default (3).
func NewService(reg aiRegistry, maxTry int, log *slog.Logger) *Service {
	if maxTry <= 0 {
		maxTry = defaultMaxAttempts
	}
	return &Service{reg: reg, log: log, maxTry: maxTry}
}

// MenuExtraction is the validated domain result the caller receives — only ever returned when it
// passed the strict schema.
type MenuExtraction struct {
	Dishes []Dish
	Model  string
}

// Dish is one validated dish. PriceMinor is int64 minor units (money rule — never a float).
type Dish struct {
	Name       string
	PriceMinor int64
	Confidence float64
	Category   string // optional; "" when the model didn't section the menu
}

// ExtractMenu resolves the active provider, calls it, hard-validates the result, and retries on a
// provider error OR a validation failure up to maxTry attempts. The caller (the aisnap worker) never
// sees a provider, a raw payload, or a parse detail — just a validated MenuExtraction or ErrExhausted.
func (s *Service) ExtractMenu(ctx context.Context, req providers.MenuExtractRequest) (MenuExtraction, error) {
	var last error
	for attempt := 1; attempt <= s.maxTry; attempt++ {
		if attempt > 1 {
			// short, ctx-aware backoff with jitter between attempts.
			backoff := time.Duration(attempt-1) * 500 * time.Millisecond
			backoff += time.Duration(rand.Int63n(int64(150 * time.Millisecond)))
			select {
			case <-ctx.Done():
				return MenuExtraction{}, ctx.Err()
			case <-time.After(backoff):
			}
		}

		prov, err := s.reg.AI(ctx)
		if err != nil {
			// A selection error is not retryable in a useful way (the config won't change mid-loop),
			// but we still spend an attempt + record it so the behaviour is uniform and logged.
			last = fmt.Errorf("select ai provider: %w", err)
			s.logAttempt(ctx, attempt, "", last)
			continue
		}

		raw, err := prov.ExtractMenu(ctx, req)
		if err != nil {
			last = fmt.Errorf("provider: %w", err)
			s.logAttempt(ctx, attempt, prov.Name(), last)
			continue
		}

		out, verr := validateMenuExtraction(raw.JSON)
		if verr != nil {
			last = fmt.Errorf("validation: %w", verr)
			s.logAttempt(ctx, attempt, prov.Name(), last)
			continue
		}

		out.Model = raw.Model
		return out, nil
	}
	return MenuExtraction{}, &ErrExhausted{Attempts: s.maxTry, Last: last}
}

func (s *Service) logAttempt(ctx context.Context, attempt int, provider string, err error) {
	logging.FromContext(ctx, s.log).Warn("ai extract attempt failed",
		"attempt", attempt, "maxAttempts", s.maxTry, "provider", provider, "reason", err.Error())
}

// --- hard validation (the Go "zod") -----------------------------------------------------------

// menuExtractionWire is the exact schema a provider must produce. DisallowUnknownFields on decode
// rejects any hallucinated extra key (zod .strict()).
type menuExtractionWire struct {
	Dishes []dishWire `json:"dishes"`
}

type dishWire struct {
	Name       string  `json:"name"`
	PriceMinor int64   `json:"priceMinor"`
	Confidence float64 `json:"confidence"`
	Category   string  `json:"category"`
}

const maxDishName = 120

// validateMenuExtraction is the strict gate. Anything off-spec is a validation FAILURE (→ retry):
// exact object shape (no unknown keys), dishes present + non-empty, each dish a non-empty bounded
// name, a NON-NEGATIVE int64 price (decoding into int64 already rejects a float or a string — the
// money rule), and confidence in [0,1]. It never partially accepts: one bad dish fails the batch so
// the model gets a clean retry rather than a half-trusted menu.
func validateMenuExtraction(raw json.RawMessage) (MenuExtraction, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return MenuExtraction{}, errors.New("empty output")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var w menuExtractionWire
	if err := dec.Decode(&w); err != nil {
		return MenuExtraction{}, fmt.Errorf("shape: %w", err)
	}
	// Reject trailing garbage after the first JSON value (a model that appended prose/another object).
	if dec.More() {
		return MenuExtraction{}, errors.New("trailing data after json object")
	}
	if len(w.Dishes) == 0 {
		return MenuExtraction{}, errors.New("no dishes")
	}
	out := MenuExtraction{Dishes: make([]Dish, 0, len(w.Dishes))}
	for i, d := range w.Dishes {
		name := strings.TrimSpace(d.Name)
		if name == "" {
			return MenuExtraction{}, fmt.Errorf("dish %d: empty name", i)
		}
		if len(name) > maxDishName {
			return MenuExtraction{}, fmt.Errorf("dish %d: name too long", i)
		}
		if d.PriceMinor < 0 {
			return MenuExtraction{}, fmt.Errorf("dish %d: negative price", i)
		}
		if d.Confidence < 0 || d.Confidence > 1 {
			return MenuExtraction{}, fmt.Errorf("dish %d: confidence out of range", i)
		}
		out.Dishes = append(out.Dishes, Dish{
			Name: name, PriceMinor: d.PriceMinor, Confidence: d.Confidence,
			Category: strings.TrimSpace(d.Category),
		})
	}
	return out, nil
}

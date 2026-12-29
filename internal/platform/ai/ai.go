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
	// NotMenu is true when the model said the image is not a menu (a food photo, a screenshot…). It is a
	// valid terminal outcome — NOT retried — and Dishes is empty. NotMenuReason is its one-line why.
	NotMenu       bool
	NotMenuReason string
}

// Dish is one validated dish. PriceMinor is int64 minor units (money rule — never a float).
type Dish struct {
	Name       string
	PriceMinor int64
	Confidence float64
	Category   string   // optional; "" when the model didn't section the menu
	PriceText  string   // the price exactly as printed ("₦8,500"), "" when none — used to cross-check PriceMinor
	Flags      []string // validation-derived review flags (e.g. "price_mismatch")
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
	// IsMenu is a pointer so an older/mock provider that omits it still validates (nil ⇒ a menu).
	IsMenu        *bool      `json:"isMenu"`
	NotMenuReason string     `json:"notMenuReason"`
	Dishes        []dishWire `json:"dishes"`
}

type dishWire struct {
	Name       string          `json:"name"`
	PriceMinor int64           `json:"priceMinor"`
	Confidence float64         `json:"confidence"`
	Category   string          `json:"category"`
	PriceText  string          `json:"priceText"`
	Variations []variationWire `json:"variations"`
}

// variationWire is one printed size/portion of a dish ("Small", "Large"). Only variations that carry a
// printed price are real; a blank grid cell must be omitted by the model (and is dropped if it isn't).
type variationWire struct {
	Label      string `json:"label"`
	PriceMinor int64  `json:"priceMinor"`
}

const maxDishName = 120

// placeholderNames are what a model writes when it can't actually read a dish. They are never real menu
// items, so they are dropped rather than published (a rotated/cropped photo used to produce "Dish").
var placeholderNames = map[string]bool{
	"dish": true, "item": true, "menu item": true, "food": true, "unknown": true, "n/a": true,
	"untitled": true, "unreadable": true, "illegible": true, "?": true,
}

func isPlaceholder(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if placeholderNames[n] {
		return true
	}
	for _, r := range n { // a name with no letter at all ("—", "123") is not a dish
		if (r >= 'a' && r <= 'z') || r > 127 {
			return false
		}
	}
	return true
}

// printedMajor pulls the first number out of a printed price ("₦8,500" → 8500, "N 2,000.50" → 2000.5).
// ok=false when there is no number or it can't be parsed.
func printedMajor(text string) (float64, bool) {
	var b strings.Builder
	started := false
	for _, r := range text {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
			started = true
		case started && r == ',':
			// thousands separator — skip
		case started && r == '.':
			b.WriteRune(r)
		case started:
			goto done
		}
	}
done:
	if b.Len() == 0 {
		return 0, false
	}
	var v float64
	if _, err := fmt.Sscanf(b.String(), "%f", &v); err != nil {
		return 0, false
	}
	return v, true
}

// validateMenuExtraction is the strict gate. Anything off-spec is a validation FAILURE (→ retry):
// exact object shape (no unknown keys), dishes present + non-empty, each dish a bounded name, a
// NON-NEGATIVE int64 price (decoding into int64 already rejects a float or a string — the money rule),
// and confidence in [0,1]. On top of shape it applies the anti-hallucination rules: an image the model
// says is not a menu is a clean "not a menu" result (never invented dishes); placeholder names are
// dropped; sizes become their own priced dishes and blank-priced sizes are dropped (no zero-price
// ghosts); duplicates collapse; and a priceMinor that disagrees with the price as printed is flagged
// `price_mismatch` with its confidence capped, so the owner reviews it instead of trusting it.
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
	if w.IsMenu != nil && !*w.IsMenu {
		reason := strings.TrimSpace(w.NotMenuReason)
		if reason == "" {
			reason = "this image does not look like a menu"
		}
		return MenuExtraction{NotMenu: true, NotMenuReason: reason}, nil
	}
	if len(w.Dishes) == 0 {
		return MenuExtraction{}, errors.New("no dishes")
	}
	out := MenuExtraction{Dishes: make([]Dish, 0, len(w.Dishes))}
	seen := map[string]bool{}
	add := func(d Dish) {
		key := strings.ToLower(d.Category) + "|" + strings.ToLower(d.Name) + "|" + fmt.Sprint(d.PriceMinor)
		if seen[key] {
			return
		}
		seen[key] = true
		out.Dishes = append(out.Dishes, d)
	}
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
		if isPlaceholder(name) {
			continue
		}
		cat := strings.TrimSpace(d.Category)
		base := Dish{Name: name, PriceMinor: d.PriceMinor, Confidence: d.Confidence, Category: cat, PriceText: strings.TrimSpace(d.PriceText)}

		// Sizes: each PRICED size is its own dish; unpriced grid cells are dropped.
		priced := 0
		for _, v := range d.Variations {
			if v.PriceMinor < 0 {
				return MenuExtraction{}, fmt.Errorf("dish %d: negative variation price", i)
			}
			label := strings.TrimSpace(v.Label)
			if v.PriceMinor == 0 || label == "" {
				continue
			}
			priced++
			sized := base
			sized.Name = name + " (" + label + ")"
			sized.PriceMinor = v.PriceMinor
			sized.PriceText = "" // the printed text covers the dish, not one size
			add(sized)
		}
		if priced > 0 {
			continue
		}

		// Cross-check the number against the printed text.
		if base.PriceMinor > 0 && base.PriceText != "" {
			if major, ok := printedMajor(base.PriceText); ok && int64(major*100+0.5) != base.PriceMinor {
				base.Flags = append(base.Flags, "price_mismatch")
				if base.Confidence > 0.4 {
					base.Confidence = 0.4
				}
			}
		}
		add(base)
	}
	if len(out.Dishes) == 0 {
		return MenuExtraction{}, errors.New("no usable dishes")
	}
	return out, nil
}

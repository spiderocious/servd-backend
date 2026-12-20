package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"

	"servd/backend/internal/platform/providers"
)

func testLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// scriptedProvider returns a queued sequence of (json, err) results, one per ExtractMenu call — so a
// test can model "invalid then valid", "error ×3", etc. Past the end it repeats the last result.
type scriptedProvider struct {
	steps []step
	calls int
}
type step struct {
	json string
	err  error
}

func (p *scriptedProvider) Name() string { return "scripted" }
func (p *scriptedProvider) ExtractMenu(ctx context.Context, req providers.MenuExtractRequest) (providers.AIRawResult, error) {
	i := p.calls
	if i >= len(p.steps) {
		i = len(p.steps) - 1
	}
	p.calls++
	s := p.steps[i]
	if s.err != nil {
		return providers.AIRawResult{}, s.err
	}
	return providers.AIRawResult{JSON: json.RawMessage(s.json), Model: "scripted"}, nil
}

// reg adapts a provider into the aiRegistry seam.
type reg struct{ p providers.AIProvider }

func (r reg) AI(ctx context.Context) (providers.AIProvider, error) { return r.p, nil }

const goodJSON = `{"dishes":[{"name":"Jollof","priceMinor":350000,"confidence":0.9}]}`

func TestExtractMenu_ValidOnce(t *testing.T) {
	p := &scriptedProvider{steps: []step{{json: goodJSON}}}
	s := NewService(reg{p: p}, 3, testLog())
	out, err := s.ExtractMenu(context.Background(), providers.MenuExtractRequest{})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(out.Dishes) != 1 || out.Dishes[0].Name != "Jollof" || out.Dishes[0].PriceMinor != 350000 {
		t.Fatalf("bad extraction: %+v", out)
	}
	if p.calls != 1 {
		t.Fatalf("should succeed on the first attempt, got %d calls", p.calls)
	}
}

func TestExtractMenu_InvalidThenValid_RetriesWithinBudget(t *testing.T) {
	p := &scriptedProvider{steps: []step{
		{json: `{"dishes":[]}`}, // invalid: empty dishes
		{json: goodJSON},         // valid
	}}
	s := NewService(reg{p: p}, 3, testLog())
	out, err := s.ExtractMenu(context.Background(), providers.MenuExtractRequest{})
	if err != nil {
		t.Fatalf("should succeed on retry, got %v", err)
	}
	if len(out.Dishes) != 1 {
		t.Fatalf("want 1 dish after retry, got %d", len(out.Dishes))
	}
	if p.calls != 2 {
		t.Fatalf("want 2 attempts (invalid then valid), got %d", p.calls)
	}
}

func TestExtractMenu_InvalidThrice_Exhausted(t *testing.T) {
	p := &scriptedProvider{steps: []step{{json: `{"dishes":[]}`}}} // always invalid
	s := NewService(reg{p: p}, 3, testLog())
	_, err := s.ExtractMenu(context.Background(), providers.MenuExtractRequest{})
	var ex *ErrExhausted
	if !errors.As(err, &ex) {
		t.Fatalf("want ErrExhausted, got %v", err)
	}
	if ex.Attempts != 3 {
		t.Fatalf("exhausted after %d, want 3", ex.Attempts)
	}
	if p.calls != 3 {
		t.Fatalf("attempt budget must cap at 3, got %d calls", p.calls)
	}
}

func TestExtractMenu_TransportErrorThrice_Exhausted(t *testing.T) {
	p := &scriptedProvider{steps: []step{{err: errors.New("transport down")}}}
	s := NewService(reg{p: p}, 3, testLog())
	_, err := s.ExtractMenu(context.Background(), providers.MenuExtractRequest{})
	var ex *ErrExhausted
	if !errors.As(err, &ex) {
		t.Fatalf("want ErrExhausted, got %v", err)
	}
	if p.calls != 3 {
		t.Fatalf("want 3 attempts, got %d", p.calls)
	}
}

// Never returns invalid data: on exhaustion the result is the zero value, no dishes leak through.
func TestExtractMenu_ExhaustedReturnsNoData(t *testing.T) {
	p := &scriptedProvider{steps: []step{{json: `{"dishes":[{"name":"","priceMinor":1,"confidence":0.5}]}`}}} // blank name
	s := NewService(reg{p: p}, 3, testLog())
	out, err := s.ExtractMenu(context.Background(), providers.MenuExtractRequest{})
	if err == nil {
		t.Fatal("want error")
	}
	if len(out.Dishes) != 0 {
		t.Fatalf("invalid data must NEVER be returned, got %+v", out.Dishes)
	}
}

// ---- validation table (the strict Go "zod") ----

func TestValidateMenuExtraction(t *testing.T) {
	cases := []struct {
		name string
		json string
		ok   bool
	}{
		{"good", goodJSON, true},
		{"good with category", `{"dishes":[{"name":"Coke","priceMinor":0,"confidence":1,"category":"Drinks"}]}`, true},
		{"zero price allowed", `{"dishes":[{"name":"Water","priceMinor":0,"confidence":0.5}]}`, true},
		{"unknown field rejected", `{"dishes":[{"name":"X","priceMinor":1,"confidence":0.5,"calories":99}]}`, false},
		{"top-level unknown field", `{"dishes":[{"name":"X","priceMinor":1,"confidence":0.5}],"extra":1}`, false},
		{"empty dishes", `{"dishes":[]}`, false},
		{"missing dishes", `{}`, false},
		{"blank name", `{"dishes":[{"name":"  ","priceMinor":1,"confidence":0.5}]}`, false},
		{"negative price", `{"dishes":[{"name":"X","priceMinor":-1,"confidence":0.5}]}`, false},
		{"float price rejected", `{"dishes":[{"name":"X","priceMinor":1.5,"confidence":0.5}]}`, false},
		{"string price rejected", `{"dishes":[{"name":"X","priceMinor":"100","confidence":0.5}]}`, false},
		{"confidence over 1", `{"dishes":[{"name":"X","priceMinor":1,"confidence":1.5}]}`, false},
		{"confidence below 0", `{"dishes":[{"name":"X","priceMinor":1,"confidence":-0.1}]}`, false},
		{"not an object", `[1,2,3]`, false},
		{"empty", ``, false},
		{"trailing garbage", `{"dishes":[{"name":"X","priceMinor":1,"confidence":0.5}]} and then prose`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := validateMenuExtraction(json.RawMessage(c.json))
			if c.ok && err != nil {
				t.Fatalf("expected valid, got %v", err)
			}
			if !c.ok && err == nil {
				t.Fatalf("expected invalid, got no error")
			}
		})
	}
}

// A name over the bound is rejected (table-separate because it builds a long string).
func TestValidate_NameTooLong(t *testing.T) {
	long := make([]byte, maxDishName+1)
	for i := range long {
		long[i] = 'a'
	}
	j := `{"dishes":[{"name":"` + string(long) + `","priceMinor":1,"confidence":0.5}]}`
	if _, err := validateMenuExtraction(json.RawMessage(j)); err == nil {
		t.Fatal("over-long name should be rejected")
	}
}

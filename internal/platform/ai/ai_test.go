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

func TestValidate_NotAMenuIsACleanResult(t *testing.T) {
	out, err := validateMenuExtraction(json.RawMessage(`{"isMenu":false,"notMenuReason":"a plate of rice","dishes":[]}`))
	if err != nil || !out.NotMenu || out.NotMenuReason == "" || len(out.Dishes) != 0 {
		t.Fatalf("got %+v err=%v", out, err)
	}
}

func TestValidate_DropsPlaceholdersDedupesAndExpandsSizes(t *testing.T) {
	j := `{"isMenu":true,"dishes":[
	  {"name":"Dish","priceMinor":100,"confidence":0.9},
	  {"name":"Suya","priceMinor":300000,"confidence":0.9,"category":"Grill"},
	  {"name":"Suya","priceMinor":300000,"confidence":0.9,"category":"Grill"},
	  {"name":"Fries","priceMinor":0,"confidence":0.9,"variations":[{"label":"Small","priceMinor":150000},{"label":"Large","priceMinor":0}]}
	]}`
	out, err := validateMenuExtraction(json.RawMessage(j))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Dishes) != 2 || out.Dishes[0].Name != "Suya" || out.Dishes[1].Name != "Fries (Small)" || out.Dishes[1].PriceMinor != 150000 {
		t.Fatalf("dishes = %+v", out.Dishes)
	}
}

func TestValidate_PriceTextMismatchIsFlagged(t *testing.T) {
	out, err := validateMenuExtraction(json.RawMessage(`{"dishes":[{"name":"Catfish","priceMinor":650000,"confidence":0.95,"priceText":"₦8,500"},{"name":"Rice","priceMinor":350000,"confidence":0.95,"priceText":"3,500"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Dishes[0].Flags) != 1 || out.Dishes[0].Flags[0] != "price_mismatch" || out.Dishes[0].Confidence > 0.4 {
		t.Fatalf("mismatch not flagged: %+v", out.Dishes[0])
	}
	if len(out.Dishes[1].Flags) != 0 {
		t.Fatalf("matching price flagged: %+v", out.Dishes[1])
	}
}

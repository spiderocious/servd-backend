package tax

import (
	"context"
	"strings"

	db "servd/backend/internal/db/gen"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// service computes tax (RFC §3f.vi) and manages tax rules. Compute is pure integer math — no float
// ever touches money — and is the single place tax is derived, so an order and a preview always
// agree. Rules are read at order time and the result frozen onto the order.
type service struct {
	repo     Repository
	currency money.Currency
}

func NewService(repo Repository, currency string) *service {
	c := money.Currency(currency)
	if currency == "" {
		c = money.NGN
	}
	return &service{repo: repo, currency: c}
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// ruleApplies reports whether a rule's applies_to matches the order context. "drinks" scoping is a
// line-level concern the order module applies to its drink lines; at the subtotal level we treat
// "drinks" as not matching a whole-order subtotal (the order module computes drink tax per line).
func ruleApplies(appliesTo string, ot OrderType) bool {
	switch appliesTo {
	case "all":
		return true
	case "dine_in":
		return ot == OrderDineIn
	case "counter":
		return ot == OrderCounter
	default: // "drinks" — handled per-line by the order module, not here
		return false
	}
}

// computeLine returns the tax amount (minor units) for one rule against a subtotal. percent uses
// basis points; included tax is extracted from a tax-inclusive subtotal. Integer rounding is
// half-up on the final division so totals are deterministic and reproducible.
func computeLine(r db.TaxRule, subtotalMinor int64) int64 {
	switch r.Calc {
	case "fixed":
		return r.FixedMinor
	case "percent":
		if r.Type == "included" {
			// subtotal already includes this tax: tax = subtotal * rate / (10000 + rate)
			denom := int64(10000) + int64(r.RateBps)
			if denom == 0 {
				return 0
			}
			return roundDiv(subtotalMinor*int64(r.RateBps), denom)
		}
		// on_top: tax = subtotal * rate / 10000
		return roundDiv(subtotalMinor*int64(r.RateBps), 10000)
	default:
		return 0
	}
}

// roundDiv does half-up integer division of a/b (b>0).
func roundDiv(a, b int64) int64 {
	if b == 0 {
		return 0
	}
	if a >= 0 {
		return (a + b/2) / b
	}
	return -((-a + b/2) / b)
}

// Compute derives the tax computation for a subtotal + order context from a rule set. Pure; the
// order module and the preview endpoint both go through here.
func (s *service) Compute(subtotal money.Money, orderType OrderType, rules []db.TaxRule) Computation {
	lines := make([]TaxLine, 0, len(rules))
	var onTopTotal int64
	for _, r := range rules {
		if !ruleApplies(r.AppliesTo, orderType) {
			continue
		}
		amt := computeLine(r, subtotal.Amount())
		if amt == 0 {
			continue
		}
		lines = append(lines, TaxLine{
			RuleID: r.ID.String(), Name: r.Name, Type: r.Type,
			Amount: money.New(amt, subtotal.Currency()), ShowOnReceipt: r.ShowOnReceipt,
		})
		if r.Type == "on_top" {
			onTopTotal += amt
		}
	}
	taxTotal := money.New(onTopTotal, subtotal.Currency())
	return Computation{
		Subtotal: subtotal,
		Lines:    lines,
		TaxTotal: taxTotal,
		Total:    subtotal.Add(taxTotal),
	}
}

// ComputeForOrder reads the active rules for the scope and computes — the cross-module seam.
func (s *service) ComputeForOrder(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, subtotal money.Money, orderType OrderType) (Computation, error) {
	rules, err := s.repo.ListActiveRules(ctx, businessID, branchID)
	if err != nil {
		return Computation{}, err
	}
	return s.Compute(subtotal, orderType, rules), nil
}

// --- owner tax-rule CRUD ---

func (s *service) ListRules(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]RuleView] {
	rows, err := s.repo.ListRules(ctx, businessID)
	if err != nil {
		return persist[[]RuleView]("list rules", err)
	}
	out := make([]RuleView, 0, len(rows))
	for _, r := range rows {
		out = append(out, toRuleView(r))
	}
	return httpx.Ok(out, CodeRules)
}

func (s *service) CreateRule(ctx context.Context, businessID uuid.UUID, in RuleInput) httpx.ServiceResult[RuleView] {
	if f := validateRule(in); f != nil {
		return failFields[RuleView](CodeValidation, f)
	}
	branchID, _ := optBranch(in.BranchID)
	row, err := s.repo.CreateRule(ctx, businessID, branchID, normalizeRule(in))
	if err != nil {
		return persist[RuleView]("create rule", err)
	}
	return httpx.Ok(toRuleView(row), CodeRuleSaved)
}

func (s *service) UpdateRule(ctx context.Context, businessID, ruleID uuid.UUID, in RuleInput) httpx.ServiceResult[RuleView] {
	existing, found, err := s.repo.GetRule(ctx, businessID, ruleID)
	if err != nil {
		return persist[RuleView]("get rule", err)
	}
	if !found {
		return fail[RuleView](CodeRuleNotFound)
	}
	if !in.ActiveSet {
		in.Active = existing.Active
	}
	if !in.ShowOnReceiptSet {
		in.ShowOnReceipt = existing.ShowOnReceipt
	}
	if f := validateRule(in); f != nil {
		return failFields[RuleView](CodeValidation, f)
	}
	row, err := s.repo.UpdateRule(ctx, businessID, ruleID, normalizeRule(in))
	if err != nil {
		return persist[RuleView]("update rule", err)
	}
	return httpx.Ok(toRuleView(row), CodeRuleUpdated)
}

func (s *service) RemoveRule(ctx context.Context, businessID, ruleID uuid.UUID) httpx.ServiceResult[struct{}] {
	if _, found, err := s.repo.GetRule(ctx, businessID, ruleID); err != nil {
		return persist[struct{}]("get rule", err)
	} else if !found {
		return fail[struct{}](CodeRuleNotFound)
	}
	if err := s.repo.SetActive(ctx, businessID, ruleID, false); err != nil {
		return persist[struct{}]("deactivate rule", err)
	}
	return httpx.Ok(struct{}{}, CodeRuleRemoved)
}

// Preview computes tax for a subtotal + order type without persisting — the money/tax preview.
func (s *service) Preview(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, in PreviewInput) httpx.ServiceResult[Computation] {
	if in.SubtotalMinor < 0 {
		return failFields[Computation](CodeValidation, map[string]string{"subtotalMinor": "must be >= 0"})
	}
	ot := OrderType(in.OrderType)
	if ot != OrderDineIn && ot != OrderCounter {
		ot = OrderDineIn
	}
	comp, err := s.ComputeForOrder(ctx, businessID, branchID, money.New(in.SubtotalMinor, s.currency), ot)
	if err != nil {
		return persist[Computation]("preview", err)
	}
	return httpx.Ok(comp, CodePreview)
}

// --- validation helpers ---

func validateRule(in RuleInput) map[string]string {
	f := map[string]string{}
	if strings.TrimSpace(in.Name) == "" {
		f["name"] = "required"
	}
	if in.Calc != "percent" && in.Calc != "fixed" {
		f["calc"] = "must be percent or fixed"
	}
	if in.Type != "on_top" && in.Type != "included" {
		f["type"] = "must be on_top or included"
	}
	switch in.AppliesTo {
	case "all", "dine_in", "counter", "drinks":
	default:
		f["appliesTo"] = "must be all, dine_in, counter or drinks"
	}
	if in.Calc == "percent" && (in.RateBps < 0 || in.RateBps > 10000) {
		f["rateBps"] = "must be between 0 and 10000 (100%)"
	}
	if in.Calc == "fixed" && in.FixedMinor < 0 {
		f["fixedMinor"] = "must be >= 0"
	}
	if len(f) == 0 {
		return nil
	}
	return f
}

func normalizeRule(in RuleInput) RuleInput {
	in.Name = strings.TrimSpace(in.Name)
	return in
}

func optBranch(s *string) (*uuid.UUID, bool) {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil, true
	}
	id, err := uuid.Parse(*s)
	if err != nil {
		return nil, false
	}
	return &id, true
}

var _ Service = (*service)(nil)

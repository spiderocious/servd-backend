package tax

import (
	"context"

	"servd/backend/internal/platform/money"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
)

// Service is the tax module's cross-module seam (RFC §3f.vi). The order module calls ComputeForOrder
// to freeze tax lines onto an order at order time; the menu/guest read calls it to preview a total.
type Service interface {
	// ComputeForOrder computes the frozen tax lines + totals for a subtotal in a branch scope and
	// order context, reading the active rules. The result is what the order module snapshots.
	ComputeForOrder(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, subtotal money.Money, orderType OrderType) (Computation, error)
}

// Repository is the Postgres persistence seam for tax rules.
type Repository interface {
	ListRules(ctx context.Context, businessID uuid.UUID) ([]db.TaxRule, error)
	ListActiveRules(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID) ([]db.TaxRule, error)
	GetRule(ctx context.Context, businessID, ruleID uuid.UUID) (db.TaxRule, bool, error)
	CreateRule(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, in RuleInput) (db.TaxRule, error)
	UpdateRule(ctx context.Context, businessID, ruleID uuid.UUID, in RuleInput) (db.TaxRule, error)
	SetActive(ctx context.Context, businessID, ruleID uuid.UUID, active bool) error
}

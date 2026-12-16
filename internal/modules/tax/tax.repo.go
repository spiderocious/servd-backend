package tax

import (
	"context"
	"errors"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepo struct{ q *db.Queries }

func NewRepo(pool *pgxpool.Pool) Repository { return &pgRepo{q: db.New(pool)} }

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func optUUID(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

func (r *pgRepo) ListRules(ctx context.Context, businessID uuid.UUID) ([]db.TaxRule, error) {
	return r.q.ListTaxRules(ctx, businessID)
}

func (r *pgRepo) ListActiveRules(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID) ([]db.TaxRule, error) {
	return r.q.ListActiveTaxRules(ctx, db.ListActiveTaxRulesParams{BusinessID: businessID, BranchID: optUUID(branchID)})
}

func (r *pgRepo) GetRule(ctx context.Context, businessID, ruleID uuid.UUID) (db.TaxRule, bool, error) {
	row, err := r.q.GetTaxRule(ctx, db.GetTaxRuleParams{ID: ruleID, BusinessID: businessID})
	if isNoRows(err) {
		return db.TaxRule{}, false, nil
	}
	return row, err == nil, err
}

func (r *pgRepo) CreateRule(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, in RuleInput) (db.TaxRule, error) {
	return r.q.CreateTaxRule(ctx, db.CreateTaxRuleParams{
		BusinessID: businessID, BranchID: optUUID(branchID), Name: in.Name,
		RateBps: in.RateBps, FixedMinor: in.FixedMinor, Calc: in.Calc, Type: in.Type,
		AppliesTo: in.AppliesTo, Active: in.Active, RegNumber: in.RegNumber, ShowOnReceipt: in.ShowOnReceipt,
	})
}

func (r *pgRepo) UpdateRule(ctx context.Context, businessID, ruleID uuid.UUID, in RuleInput) (db.TaxRule, error) {
	return r.q.UpdateTaxRule(ctx, db.UpdateTaxRuleParams{
		ID: ruleID, BusinessID: businessID, Name: in.Name, RateBps: in.RateBps, FixedMinor: in.FixedMinor,
		Calc: in.Calc, Type: in.Type, AppliesTo: in.AppliesTo, Active: in.Active,
		RegNumber: in.RegNumber, ShowOnReceipt: in.ShowOnReceipt,
	})
}

func (r *pgRepo) SetActive(ctx context.Context, businessID, ruleID uuid.UUID, active bool) error {
	return r.q.SetTaxRuleActive(ctx, db.SetTaxRuleActiveParams{ID: ruleID, BusinessID: businessID, Active: active})
}

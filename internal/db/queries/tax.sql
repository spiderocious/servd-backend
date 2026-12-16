-- Tax rule queries (RFC §3f.vi). Active rules are read at order time and frozen onto the order.

-- name: ListTaxRules :many
SELECT * FROM tax_rules WHERE business_id = $1 ORDER BY created_at;

-- name: ListActiveTaxRules :many
-- Active rules for a branch scope: rules scoped to this branch OR to all branches (branch_id NULL).
SELECT * FROM tax_rules
WHERE business_id = sqlc.arg(business_id)
  AND active
  AND (branch_id IS NULL OR branch_id = sqlc.narg(branch_id))
ORDER BY created_at;

-- name: GetTaxRule :one
SELECT * FROM tax_rules WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: CreateTaxRule :one
INSERT INTO tax_rules (business_id, branch_id, name, rate_bps, fixed_minor, calc, type, applies_to, active, reg_number, show_on_receipt)
VALUES (sqlc.arg(business_id), sqlc.narg(branch_id), sqlc.arg(name), sqlc.arg(rate_bps), sqlc.arg(fixed_minor),
        sqlc.arg(calc), sqlc.arg(type), sqlc.arg(applies_to), sqlc.arg(active), sqlc.narg(reg_number), sqlc.arg(show_on_receipt))
RETURNING *;

-- name: UpdateTaxRule :one
UPDATE tax_rules
SET name = sqlc.arg(name), rate_bps = sqlc.arg(rate_bps), fixed_minor = sqlc.arg(fixed_minor),
    calc = sqlc.arg(calc), type = sqlc.arg(type), applies_to = sqlc.arg(applies_to),
    active = sqlc.arg(active), reg_number = sqlc.narg(reg_number), show_on_receipt = sqlc.arg(show_on_receipt),
    version = version + 1, updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: SetTaxRuleActive :exec
UPDATE tax_rules SET active = sqlc.arg(active), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

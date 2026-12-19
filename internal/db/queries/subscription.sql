-- Subscription / plan / invoice queries (RFC §3f.iii-v, §6e). Plans are server-owned (seeded by
-- migration, read-only here). One subscription per business. Servd runs its OWN renewal scheduler,
-- so the worker selects due subscriptions by (status, current_period_end).

-- ===== plans (read-only catalogue) =====

-- name: ListActivePlans :many
SELECT * FROM plans WHERE active = true ORDER BY sort_order;

-- name: GetPlan :one
SELECT * FROM plans WHERE id = $1;

-- name: GetPlanByCode :one
SELECT * FROM plans WHERE code = $1;

-- ===== subscriptions =====

-- name: CreateSubscription :one
INSERT INTO subscriptions (business_id, plan_id, cycle, status, provider, card_auth_ref,
                           trial_ends_at, current_period_end)
VALUES (sqlc.arg(business_id), sqlc.arg(plan_id), sqlc.arg(cycle), sqlc.arg(status),
        sqlc.arg(provider), sqlc.narg(card_auth_ref), sqlc.narg(trial_ends_at),
        sqlc.narg(current_period_end))
RETURNING *;

-- name: GetSubscription :one
SELECT * FROM subscriptions WHERE id = sqlc.arg(id);

-- name: GetSubscriptionForBusiness :one
SELECT * FROM subscriptions WHERE business_id = sqlc.arg(business_id);

-- name: SetSubscriptionPlan :one
-- Switching plan/cycle also clears any scheduled cancellation (FLAG-18): picking a new plan is an
-- unambiguous "I'm keeping this subscription" signal, and there is no separate uncancel endpoint, so
-- without this a plan change on a cancel-scheduled subscription would silently leave it still set to
-- cancel at period end with no way to undo it. current_period_end is left untouched — the next
-- renewal advances it; a plan change does not re-bill mid-period.
UPDATE subscriptions
SET plan_id = sqlc.arg(plan_id), cycle = sqlc.arg(cycle),
    cancel_at_period_end = false, updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: SetSubscriptionCardAuth :one
UPDATE subscriptions
SET card_auth_ref = sqlc.arg(card_auth_ref), provider = sqlc.arg(provider), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: SetSubscriptionStatus :one
UPDATE subscriptions
SET status = sqlc.arg(status), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: PauseSubscription :one
UPDATE subscriptions
SET status = 'paused', paused_until = sqlc.narg(paused_until), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND status = 'active'
RETURNING *;

-- name: ResumeSubscription :one
UPDATE subscriptions
SET status = 'active', paused_until = NULL, updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND status = 'paused'
RETURNING *;

-- name: ScheduleSubscriptionCancel :one
UPDATE subscriptions
SET cancel_at_period_end = true, updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: RenewSubscription :one
-- Called by the renewal scheduler after a successful charge: advance the period, clear dunning.
UPDATE subscriptions
SET status = 'active', current_period_end = sqlc.arg(current_period_end),
    trial_ends_at = NULL, failed_charges = 0, updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: MarkSubscriptionPastDue :one
-- Called on a failed renewal charge: increment dunning counter, flip to past_due.
UPDATE subscriptions
SET status = 'past_due', failed_charges = failed_charges + 1, updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: CancelSubscriptionNow :one
UPDATE subscriptions
SET status = 'cancelled', cancel_at_period_end = false, updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: ListDueSubscriptions :many
-- The renewal scheduler's selector: trialing/active/past_due whose period/trial has elapsed.
SELECT * FROM subscriptions
WHERE status IN ('trialing', 'active', 'past_due')
  AND current_period_end IS NOT NULL
  AND current_period_end <= sqlc.arg(now)
ORDER BY current_period_end
LIMIT sqlc.arg(lim);

-- ===== invoices =====

-- name: CreateInvoice :one
INSERT INTO invoices (subscription_id, business_id, amount_minor, currency, period_start,
                      period_end, status, payment_id, plan_code, plan_name, cycle)
VALUES (sqlc.arg(subscription_id), sqlc.arg(business_id), sqlc.arg(amount_minor),
        sqlc.arg(currency), sqlc.arg(period_start), sqlc.arg(period_end), sqlc.arg(status),
        sqlc.narg(payment_id), sqlc.narg(plan_code), sqlc.narg(plan_name), sqlc.narg(cycle))
RETURNING *;

-- name: UpdateBillingEmail :one
-- #12: set/clear the billing contact email on a business's subscription. Blank clears it (NULL ⇒
-- falls back to the owner's account email when invoices are sent).
UPDATE subscriptions SET billing_email = sqlc.narg(billing_email), updated_at = now()
WHERE business_id = sqlc.arg(business_id)
RETURNING *;

-- name: GetInvoice :one
SELECT * FROM invoices WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: SetInvoiceStatus :one
UPDATE invoices
SET status = sqlc.arg(status), payment_id = COALESCE(sqlc.narg(payment_id), payment_id),
    pdf_ref = COALESCE(sqlc.narg(pdf_ref), pdf_ref)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: ListInvoicesForSubscription :many
SELECT * FROM invoices WHERE subscription_id = sqlc.arg(subscription_id)
ORDER BY created_at DESC LIMIT sqlc.arg(lim);

-- name: ListInvoicesForBusiness :many
SELECT * FROM invoices WHERE business_id = sqlc.arg(business_id)
ORDER BY created_at DESC LIMIT sqlc.arg(lim);

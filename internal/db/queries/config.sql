-- Reference data queries (RFC §3j), served by the config module. Call reasons resolve the active
-- set as: a business's own rows if it has any, else the platform defaults (business_id IS NULL).

-- name: ListPlatformCallReasons :many
SELECT * FROM call_reasons WHERE business_id IS NULL AND active ORDER BY sort_order, label;

-- name: ListBusinessCallReasons :many
SELECT * FROM call_reasons WHERE business_id = $1 AND active ORDER BY sort_order, label;

-- name: CountBusinessCallReasons :one
SELECT count(*) FROM call_reasons WHERE business_id = $1;

-- name: CreateCallReason :one
INSERT INTO call_reasons (business_id, label, active, sort_order, is_system)
VALUES (sqlc.narg(business_id), sqlc.arg(label), true, sqlc.arg(sort_order), false)
RETURNING *;

-- name: GetCallReason :one
SELECT * FROM call_reasons WHERE id = $1;

-- name: UpdateCallReason :one
UPDATE call_reasons SET label = sqlc.arg(label), active = sqlc.arg(active), sort_order = sqlc.arg(sort_order)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: DeactivateCallReason :exec
UPDATE call_reasons SET active = false WHERE id = $1;

-- name: ListCurrencies :many
SELECT * FROM currencies WHERE active ORDER BY code;

-- name: ListExchangeRates :many
SELECT * FROM exchange_rates ORDER BY base_code, quote_code;

-- name: ListRestaurantTypes :many
SELECT * FROM restaurant_types WHERE active ORDER BY sort_order, label;

-- name: ListGeoStates :many
SELECT * FROM geo_states ORDER BY sort_order;

-- Sprint 016 (Bachs hardening) — the in-flight renewal charge. A Bachs off-session renewal charge
-- (POST /v1/charges) settles asynchronously: it comes back "open" and becomes "succeeded" a second or
-- two later. The renewal worker polls briefly in-call, but if the charge is still settling when that
-- window ends, the renewal must NOT create a fresh charge on the next tick (that would double-bill and
-- burn Bachs's forever-unique references). Instead it parks the charge's "ch_..." payment id here, and
-- the next tick VERIFIES that same charge (GET /v1/payments/{id}) rather than re-charging. Cleared once
-- the charge reaches a terminal state (succeeded → finalize + clear; failed → dunning + clear).
-- NULL in the steady state. Additive, forward-only.
ALTER TABLE subscriptions ADD COLUMN pending_charge_ref TEXT;

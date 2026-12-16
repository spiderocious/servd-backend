-- Phase 5 — SaaS subscription billing (RFC §3f.iii-v, §6e). Plans are SERVER-OWNED and gate
-- features; Servd runs its OWN renewal scheduler (Payshiga has no native subscriptions) charging a
-- stored card-auth at current_period_end. Subscription: trialing → active → past_due → cancelled,
-- plus active ↔ paused.

-- ===== plans (server-owned catalogue, RFC §3f.iv) =====
-- prices is a jsonb map of cycle → minor units, e.g. {"monthly":500000,"quarterly":1350000,"annual":5000000}.
-- limits + features are jsonb the feature-gate reads. Plans are seeded here, edited by migration only.
CREATE TABLE plans (
    id            UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    code          TEXT        NOT NULL UNIQUE,              -- starter | pro | business
    name          TEXT        NOT NULL,
    currency      TEXT        NOT NULL DEFAULT 'NGN',
    prices        JSONB       NOT NULL DEFAULT '{}'::jsonb, -- cycle -> minor units
    limits        JSONB       NOT NULL DEFAULT '{}'::jsonb, -- {staff, kitchens, custom_roles, categories, items}
    features      JSONB       NOT NULL DEFAULT '{}'::jsonb, -- {ai_snap, refund_approvals, csv_export, splits, priority_support}
    sort_order    INT         NOT NULL DEFAULT 0,
    active        BOOLEAN     NOT NULL DEFAULT true,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ===== subscriptions (RFC §3f.iii, state machine §3g.v) =====
CREATE TABLE subscriptions (
    id                 UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id        UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    plan_id            UUID        NOT NULL REFERENCES plans(id) ON DELETE RESTRICT,
    cycle              TEXT        NOT NULL DEFAULT 'monthly' CHECK (cycle IN ('monthly','quarterly','annual')),
    status             TEXT        NOT NULL DEFAULT 'trialing'
                         CHECK (status IN ('trialing','active','past_due','paused','cancelled')),
    provider           TEXT        NOT NULL DEFAULT 'mock',
    card_auth_ref      TEXT,                                -- the stored authorization we recur on
    trial_ends_at      TIMESTAMPTZ,
    current_period_end TIMESTAMPTZ,
    paused_until       TIMESTAMPTZ,                         -- pause ≤ 3 months
    cancel_at_period_end BOOLEAN   NOT NULL DEFAULT false,  -- cancel stays active to period end
    failed_charges     INT         NOT NULL DEFAULT 0,      -- dunning counter
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- one subscription per business
CREATE UNIQUE INDEX uq_subscription_business ON subscriptions (business_id);
CREATE INDEX idx_subscription_renewal ON subscriptions (status, current_period_end);

-- ===== invoices (RFC §3f.v) =====
CREATE TABLE invoices (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    subscription_id UUID        NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
    business_id     UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    amount_minor    BIGINT      NOT NULL,
    currency        TEXT        NOT NULL DEFAULT 'NGN',
    period_start    TIMESTAMPTZ NOT NULL,
    period_end      TIMESTAMPTZ NOT NULL,
    status          TEXT        NOT NULL DEFAULT 'open' CHECK (status IN ('paid','open','failed')),
    payment_id      UUID        REFERENCES payments(id) ON DELETE SET NULL,
    pdf_ref         TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_invoice_subscription ON invoices (subscription_id);

-- now that subscriptions exists, point payments.subscription_id at it
ALTER TABLE payments
    ADD CONSTRAINT fk_payment_subscription FOREIGN KEY (subscription_id) REFERENCES subscriptions(id) ON DELETE SET NULL;

-- ===== payouts: add the manager-approval gate (RFC §6h) =====
-- 000006 created payouts with status processing|completed|failed. A payout must first be
-- REQUESTED and APPROVED by a manager before it executes; add the states + actor columns.
ALTER TABLE payouts DROP CONSTRAINT IF EXISTS payouts_status_check;
ALTER TABLE payouts
    ADD COLUMN IF NOT EXISTS requested_by UUID REFERENCES users(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS approved_by  UUID REFERENCES users(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS approved_at  TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS failure_reason TEXT,
    ALTER COLUMN status SET DEFAULT 'requested';
ALTER TABLE payouts
    ADD CONSTRAINT payouts_status_check
    CHECK (status IN ('requested','approved','processing','completed','failed','rejected'));

-- ===== seed the three server-owned plans (RFC §3f.iv, §6e.iii) =====
-- Prices in NGN minor units (kobo). Annual = ~2 months free vs monthly×12.
INSERT INTO plans (code, name, prices, limits, features, sort_order) VALUES
 ('starter', 'Starter',
  '{"monthly":500000,"quarterly":1350000,"annual":5000000}'::jsonb,
  '{"staff":3,"kitchens":1,"custom_roles":0,"categories":5,"items":50}'::jsonb,
  '{"ai_snap":false,"refund_approvals":false,"csv_export":false,"splits":false,"priority_support":false}'::jsonb, 1),
 ('pro', 'Pro',
  '{"monthly":1500000,"quarterly":4050000,"annual":15000000}'::jsonb,
  '{"staff":15,"kitchens":3,"custom_roles":5,"categories":50,"items":500}'::jsonb,
  '{"ai_snap":true,"refund_approvals":true,"csv_export":true,"splits":true,"priority_support":false}'::jsonb, 2),
 ('business', 'Business',
  '{"monthly":4000000,"quarterly":10800000,"annual":40000000}'::jsonb,
  '{"staff":-1,"kitchens":-1,"custom_roles":-1,"categories":-1,"items":-1}'::jsonb,
  '{"ai_snap":true,"refund_approvals":true,"csv_export":true,"splits":true,"priority_support":true}'::jsonb, 3);

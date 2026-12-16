-- 000004 — ordering + kitchen tickets + table sessions (RFC §3d, §3g). An order is placed by a
-- guest (or staff), priced server-side with tax frozen on; a ticket is the kitchen's money-free
-- view of it; a table session groups a table's open orders for batch settle. State machines are
-- enforced in the service; the CHECK constraints here are the backstop.

-- ---------------------------------------------------------------------------
-- Table sessions (RFC §3d.iv) — a table's open run; groups orders for batch settle.
-- ---------------------------------------------------------------------------
CREATE TABLE table_sessions (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id      UUID        NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    table_id       UUID        NOT NULL REFERENCES tables(id) ON DELETE CASCADE,
    opened_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    closed_at      TIMESTAMPTZ,
    seated_count   INT,
    owner_user_id  UUID        REFERENCES users(id) ON DELETE SET NULL, -- waiter assignment
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_tablesession_table ON table_sessions (table_id);
CREATE INDEX idx_tablesession_open ON table_sessions (branch_id) WHERE closed_at IS NULL;

-- ---------------------------------------------------------------------------
-- Orders (RFC §3d.i). ref is a human SV-ORD-… string. Money is stored in minor units + currency.
-- tax_lines are frozen JSON (the tax module's Computation at order time).
-- ---------------------------------------------------------------------------
CREATE TABLE orders (
    id                 UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    ref                TEXT        NOT NULL,
    business_id        UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id          UUID        NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    table_id           UUID        REFERENCES tables(id) ON DELETE SET NULL,
    session_id         UUID        REFERENCES table_sessions(id) ON DELETE SET NULL,
    status             TEXT        NOT NULL DEFAULT 'incoming'
                         CHECK (status IN ('incoming','preparing','ready','served','voided')),
    currency           TEXT        NOT NULL DEFAULT 'NGN',
    subtotal_minor     BIGINT      NOT NULL DEFAULT 0,
    discount_minor     BIGINT      NOT NULL DEFAULT 0,
    service_charge_minor BIGINT    NOT NULL DEFAULT 0,
    tax_total_minor    BIGINT      NOT NULL DEFAULT 0,
    total_minor        BIGINT      NOT NULL DEFAULT 0,
    tax_lines          JSONB       NOT NULL DEFAULT '[]'::jsonb,   -- frozen tax Computation lines
    payment_state      TEXT        NOT NULL DEFAULT 'unpaid'
                         CHECK (payment_state IN ('unpaid','paid','refunded','partial')),
    payment_mode       TEXT        NOT NULL DEFAULT 'after'
                         CHECK (payment_mode IN ('before','after')),
    prep_target_minutes INT        NOT NULL DEFAULT 15,
    note               TEXT,
    placed_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at         TIMESTAMPTZ,
    ready_at           TIMESTAMPTZ,
    served_at          TIMESTAMPTZ,
    voided_at          TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_order_ref ON orders (ref);
CREATE INDEX idx_order_branch_status ON orders (branch_id, status);
CREATE INDEX idx_order_session ON orders (session_id);
CREATE INDEX idx_order_table ON orders (table_id);

-- Order lines (RFC §3d.ii) — labels + price SNAPSHOTTED at order time so later menu edits never
-- rewrite history.
CREATE TABLE order_lines (
    id                   UUID     PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id             UUID     NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
    item_id              UUID     NOT NULL,               -- soft ref; the item may later change/vanish
    item_name_snapshot   TEXT     NOT NULL,
    variation_id         UUID,
    variation_label_snapshot TEXT,
    side_ids             TEXT[]   NOT NULL DEFAULT '{}',  -- UUID strings; TEXT[] so the pgx array
                                                           -- codec needs no google-uuid element
                                                           -- registration (stays pooler-safe, no dep)
    side_labels_snapshot TEXT[]   NOT NULL DEFAULT '{}',
    qty                  INT      NOT NULL CHECK (qty > 0),
    unit_price_minor     BIGINT   NOT NULL,
    line_total_minor     BIGINT   NOT NULL,
    note                 TEXT,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_orderline_order ON order_lines (order_id);

-- ---------------------------------------------------------------------------
-- Tickets (RFC §3d.iii) — the kitchen's money-free view. late is DERIVED (service computes it from
-- prep target + started_at against the server clock), not stored.
-- ---------------------------------------------------------------------------
CREATE TABLE tickets (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id       UUID        NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id      UUID        NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    station_id     UUID,
    status         TEXT        NOT NULL DEFAULT 'new'
                     CHECK (status IN ('new','preparing','ready')),
    note           TEXT,
    new_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at     TIMESTAMPTZ,
    ready_at       TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_ticket_order ON tickets (order_id);
CREATE INDEX idx_ticket_branch_status ON tickets (branch_id, status);

-- Per-line done ticks (RFC §3g.ii). One row per order line, flipped done in `preparing`.
CREATE TABLE ticket_line_states (
    ticket_id      UUID        NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
    order_line_id  UUID        NOT NULL REFERENCES order_lines(id) ON DELETE CASCADE,
    done           BOOLEAN     NOT NULL DEFAULT false,
    done_at        TIMESTAMPTZ,
    PRIMARY KEY (ticket_id, order_line_id)
);

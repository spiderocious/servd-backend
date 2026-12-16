-- Phase 3 — Service domain: waiter calls + shifts (RFC §3e, §3g.iii). Calls route to the waiters
-- covering an area; first-accept wins; only `done` counts toward response time. Shifts can be
-- pre-assigned ahead of time (schedule-ahead, §1e.i) and then go on/break/off during service.

-- ===== calls (RFC §3e.i, state machine §3g.iii) =====
-- status: waiting → accepted → done, plus cancelled (from waiting|accepted). `taking_longer` is
-- DERIVED at read time from created_at + estimate_seconds, never stored. A call may be passed many
-- times while waiting (recorded in call_passes). reason_id references the admin-managed call_reasons
-- row (§3j) so the guest sheet and the owner report read one source.
CREATE TABLE calls (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id       UUID        NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    table_id        UUID        REFERENCES tables(id) ON DELETE SET NULL,
    area_id         UUID        REFERENCES areas(id) ON DELETE SET NULL,
    status          TEXT        NOT NULL DEFAULT 'waiting'
                                CHECK (status IN ('waiting','accepted','done','cancelled')),
    reason_id       UUID        REFERENCES call_reasons(id) ON DELETE SET NULL,
    note            TEXT        CHECK (note IS NULL OR char_length(note) <= 140),
    source          TEXT        NOT NULL DEFAULT 'guest' CHECK (source IN ('guest','kitchen')),
    estimate_seconds INT        NOT NULL DEFAULT 0,          -- server estimate shown to the guest
    linked_order_id UUID        REFERENCES orders(id) ON DELETE SET NULL, -- kitchen "order is late"
    accepted_by     UUID        REFERENCES users(id) ON DELETE SET NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    accepted_at     TIMESTAMPTZ,
    done_at         TIMESTAMPTZ,
    cancelled_at    TIMESTAMPTZ
);
CREATE INDEX idx_call_branch_status ON calls (branch_id, status);
CREATE INDEX idx_call_area ON calls (area_id);
CREATE INDEX idx_call_table ON calls (table_id);
-- One active guest call per table at a time (the 1/2-min throttle is enforced in-service by time;
-- this partial unique index stops two *concurrent* waiting guest calls for the same table).
CREATE UNIQUE INDEX uq_call_one_active_guest_per_table
    ON calls (table_id)
    WHERE status = 'waiting' AND source = 'guest' AND table_id IS NOT NULL;

-- A pass hands a waiting call back to the pool; recorded for the owner report (who passed, when, why).
CREATE TABLE call_passes (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    call_id         UUID        NOT NULL REFERENCES calls(id) ON DELETE CASCADE,
    staff_id        UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    reason          TEXT,
    passed_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_callpass_call ON call_passes (call_id);

-- ===== shifts (RFC §3e.ii) =====
-- state: scheduled (pre-assigned ahead) → on (waiter signs in) → break ↔ on → off (handover).
-- areas_planned is set when scheduled; areas_tonight is the live set after sign-in (may differ).
CREATE TABLE shifts (
    id                UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id       UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    user_id           UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    branch_id         UUID        NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    state             TEXT        NOT NULL DEFAULT 'scheduled'
                                  CHECK (state IN ('scheduled','on','break','off')),
    scheduled_start   TIMESTAMPTZ,
    scheduled_end     TIMESTAMPTZ,
    areas_planned     TEXT[]      NOT NULL DEFAULT '{}',  -- UUID strings (TEXT[] — see order_lines.side_ids)
    areas_tonight     TEXT[]      NOT NULL DEFAULT '{}',
    started_at        TIMESTAMPTZ,
    break_started_at  TIMESTAMPTZ,
    cover_user_id     UUID        REFERENCES users(id) ON DELETE SET NULL,
    ends_at           TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_shift_user ON shifts (user_id);
CREATE INDEX idx_shift_branch_state ON shifts (branch_id, state);
CREATE INDEX idx_shift_scheduled ON shifts (branch_id, scheduled_start);
-- A user has at most one live (on|break) shift at a time.
CREATE UNIQUE INDEX uq_shift_one_live_per_user
    ON shifts (user_id)
    WHERE state IN ('on','break');

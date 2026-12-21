-- Outbox retry backoff. Until now a failing event was retried on EVERY worker tick (1s) forever,
-- which hammers a down provider and lets stuck head-of-queue rows starve newer events. Failed events
-- now carry a next_attempt_at (exponential, capped at 60s) and the drain skips them until it elapses.
ALTER TABLE outbox_events ADD COLUMN next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now();

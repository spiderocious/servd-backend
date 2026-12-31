-- Sprint 021 P3 (F6): the resumable onboarding WIZARD state — distinct from the existing `onboarding`
-- table (a dismiss-only dashboard setup-card). This tracks a business through the gated pre-app flow:
-- profile → location → plan+checkout (mandatory gate) → payout (skippable). One row per business,
-- created when the business is provisioned via POST /onboarding/businesses.
--
-- `current_step` is where a resume lands; `steps_done` is the set of completed step ids (server owns
-- done-ness). `can_enter_app` is derived in code from steps_done (checkout done), not stored. A business
-- is "live" only once checkout passes; an abandoned draft keeps its progress here so the owner resumes
-- at the exact step (D4).
CREATE TABLE onboarding_progress (
    business_id  uuid PRIMARY KEY REFERENCES businesses(id) ON DELETE CASCADE,
    current_step text NOT NULL DEFAULT 'profile',
    steps_done   text[] NOT NULL DEFAULT '{}',
    started_at   timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT onboarding_progress_step_valid
        CHECK (current_step IN ('profile', 'location', 'plan', 'payout', 'done'))
);

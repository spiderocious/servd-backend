-- #28: onboarding / setup-progress. The dashboard setup checklist's STEP state is derived live from
-- real signals (logo_url set, and whether menu/tables/staff rows exist) — so it always reflects
-- reality and can't drift. The only thing that needs persisting is whether the owner has DISMISSED
-- the card (a user action with no other signal). One row per business, created lazily on first
-- dismiss (absence ⇒ not dismissed).
CREATE TABLE onboarding (
    business_id  UUID        PRIMARY KEY REFERENCES businesses(id) ON DELETE CASCADE,
    dismissed    BOOLEAN     NOT NULL DEFAULT false,
    dismissed_at TIMESTAMPTZ,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

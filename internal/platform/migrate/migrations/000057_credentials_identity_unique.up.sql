-- Sprint 021 P1 fix: UpsertCredentialsByIdentity uses ON CONFLICT (identity_id), but 000056 created the
-- uniqueness as a PARTIAL index (WHERE identity_id IS NOT NULL), which Postgres cannot use for ON
-- CONFLICT inference (SQLSTATE 42P10). Replace it with a plain UNIQUE constraint. All credential rows
-- were backfilled with an identity_id in 000056, so none is NULL; new rows always set it.
DROP INDEX IF EXISTS uq_credentials_identity;

-- Any stray NULLs (defensive; none expected) would block the NOT NULL — drop such orphan rows. A
-- credential row with no identity is unreachable by the new auth path anyway.
DELETE FROM credentials WHERE identity_id IS NULL;

ALTER TABLE credentials ALTER COLUMN identity_id SET NOT NULL;
ALTER TABLE credentials ADD CONSTRAINT uq_credentials_identity UNIQUE (identity_id);

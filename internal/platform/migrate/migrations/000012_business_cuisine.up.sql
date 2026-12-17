-- FLAG-09: capture the restaurant's cuisine at onboarding. The sign-up form already collects
-- cuisineType but the API had nowhere to persist it (type/state/lga all had homes; cuisine did not).
-- Nullable, free-text ref-data value, mirroring businesses.type.
ALTER TABLE businesses ADD COLUMN cuisine TEXT;

-- FLAG-12: the owner tables UI wanted a short tag (e.g. "T1") distinct from the display label
-- ("Table 8"), plus a free-text note ("Window seat"). label stays the primary, required name; tag
-- and note are optional, nullable additions so existing rows and the thin create path are unaffected.
ALTER TABLE tables ADD COLUMN tag  TEXT;
ALTER TABLE tables ADD COLUMN note TEXT;

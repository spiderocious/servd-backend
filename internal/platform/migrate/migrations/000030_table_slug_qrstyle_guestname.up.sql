-- note-2 #42: the owner's table-creation flow lets an owner (1) pick a short, readable table link
-- (slug) printed under the QR, (2) style the QR the guests scan (colour, centre logo, frame, label,
-- call-to-action) and (3) require guests to give their name before ordering. All three belong to the
-- TABLE, so they live on it.
--
--  slug               a custom guest short-link code (e.g. "peppersoup-t04"). It resolves like a QR
--                     token (see identity.ResolveTableToken), so it works for the menu, orders, calls
--                     and scan analytics with no per-module change. Globally unique, case-insensitive
--                     (it is the path of a shared public URL); NULL = the table only has its random
--                     QR code.
--  qr_style           JSON {colour, logo, frame, label, cta}; '{}' = the defaults (brand colour,
--                     logo on, card frame). Validated in the service, not here.
--  require_guest_name when true the guest app must ask for the guest's name before an order.
ALTER TABLE tables ADD COLUMN slug               TEXT;
ALTER TABLE tables ADD COLUMN qr_style           JSONB   NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE tables ADD COLUMN require_guest_name BOOLEAN NOT NULL DEFAULT false;
CREATE UNIQUE INDEX uq_tables_slug ON tables (lower(slug)) WHERE slug IS NOT NULL;

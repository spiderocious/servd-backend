-- #6: owner Settings → Profile shows business-level contact + registration fields the API had no
-- home for. All nullable, free-text (mirroring businesses.type/cuisine) — a business is valid without
-- any of them; the Profile form treats every one as optional. Distinct from the owner USER's
-- email/phone (on users via /me): these are the BUSINESS's public/registered details.
ALTER TABLE businesses
    ADD COLUMN legal_name TEXT,   -- registered/legal entity name (vs the trading "name")
    ADD COLUMN email      TEXT,   -- business contact email
    ADD COLUMN phone      TEXT,   -- business contact phone
    ADD COLUMN cac_number TEXT,   -- Corporate Affairs Commission (RC) number
    ADD COLUMN tax_id     TEXT,   -- Tax Identification Number (TIN)
    ADD COLUMN logo_url   TEXT;   -- uploaded logo (image lives in the uploads bucket; this is its URL)

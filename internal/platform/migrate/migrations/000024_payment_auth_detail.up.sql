-- #18 (owner Payments history "Card •• 4417 / Bank transfer · GTBank / USSD · *737#"): persist the
-- method detail the provider reports on a successful charge, so the history can show more than the
-- coarse channel. All nullable — a provider that doesn't report a field, or a cash payment, leaves
-- it NULL and the label falls back to method + channel.
--
-- Privacy note: card_last4 is the last four digits only (never the full PAN, never CVV — those never
-- reach Servd); it is the standard masked identifier shown on receipts.
ALTER TABLE payments ADD COLUMN card_brand TEXT; -- e.g. 'visa', 'mastercard'
ALTER TABLE payments ADD COLUMN card_last4 TEXT; -- last 4 digits only
ALTER TABLE payments ADD COLUMN bank_name  TEXT; -- e.g. 'GTBank' (transfer)
ALTER TABLE payments ADD COLUMN ussd_code  TEXT; -- e.g. '*737#' (USSD)

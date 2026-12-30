-- Sprint 016 (Bachs gaps) — payout destination objects. Bachs's Payouts product requires registering a
-- payout DESTINATION once (POST /v1/payouts/destinations → a "pd_..." id) and reusing that id on every
-- transfer; Payshiga/Paystack carry raw bank details on each call and have no such object. This column
-- stores the provider-side destination id for a Bachs-active platform; it stays NULL for the two
-- raw-detail providers, which is why it is nullable with no default and needs no backfill (every
-- existing row predates Bachs payouts and stays NULL forever unless re-added under a Bachs-active
-- platform). Additive, forward-only (pre-launch).
ALTER TABLE payout_accounts ADD COLUMN provider_destination_id TEXT;

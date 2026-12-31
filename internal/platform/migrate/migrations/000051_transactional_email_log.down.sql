-- Rollback sprint 019 F4 email log. Nothing references it, so a clean drop.
DROP TABLE IF EXISTS transactional_email_log;

-- Reverse of 000003. Drop in FK-safe order; restore table_tokens to its pre-003 state.

DROP TABLE IF EXISTS geo_states;
DROP TABLE IF EXISTS restaurant_types;
DROP TABLE IF EXISTS exchange_rates;
DROP TABLE IF EXISTS currencies;
DROP TABLE IF EXISTS call_reasons;
DROP TABLE IF EXISTS tax_rules;
DROP TABLE IF EXISTS availability_states;
DROP TABLE IF EXISTS items;
DROP TABLE IF EXISTS sides;
DROP TABLE IF EXISTS side_sets;
DROP TABLE IF EXISTS variations;
DROP TABLE IF EXISTS variation_sets;
DROP TABLE IF EXISTS categories;
DROP TABLE IF EXISTS menu_group_tables;
DROP TABLE IF EXISTS menu_groups;

-- table_tokens.table_id FK was added in 000003; drop it before dropping tables.
ALTER TABLE table_tokens DROP CONSTRAINT IF EXISTS fk_tabletoken_table;
DROP TABLE IF EXISTS tables;

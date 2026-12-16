-- 000003 — menu domain + tax rules + reference data (RFC §3c, §3f.vi, §3j). Postgres is the source
-- of truth. The guest read composes menu_groups → categories → items → variation/side sets with a
-- live availability_states overlay (the kitchen 86-board). Tax rules are computed + frozen onto an
-- order at order time. Reference data (call reasons, currencies, rates, geo, types) is server-owned
-- and served by the config module; call reasons + currencies + rates are seeded here.

-- ---------------------------------------------------------------------------
-- Tables (physical) + the table_tokens FK that §000002 deferred (RFC §3b.v, §3g.vi)
-- ---------------------------------------------------------------------------
CREATE TABLE tables (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id      UUID        NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    area_id        UUID        REFERENCES areas(id) ON DELETE SET NULL,
    label          TEXT        NOT NULL,                     -- 'T1', 'Patio 4'
    seats          INT         NOT NULL DEFAULT 2,
    status         TEXT        NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused','inactive')),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_table_branch ON tables (branch_id);
CREATE INDEX idx_table_area ON tables (area_id);

-- Now that `tables` exists, point table_tokens.table_id at it.
ALTER TABLE table_tokens
    ADD CONSTRAINT fk_tabletoken_table FOREIGN KEY (table_id) REFERENCES tables(id) ON DELETE CASCADE;

-- ---------------------------------------------------------------------------
-- Menu domain (RFC §3c). A menu_group is branch-scopable (all branches or one) and holds its own
-- categories/items; variation sets + side sets are reusable within a group.
-- ---------------------------------------------------------------------------
CREATE TABLE menu_groups (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id      UUID        REFERENCES branches(id) ON DELETE CASCADE,  -- NULL = all branches
    name           TEXT        NOT NULL,
    color          TEXT,
    z_order        INT         NOT NULL DEFAULT 0,
    live           BOOLEAN     NOT NULL DEFAULT false,       -- published + visible to guests
    schedule       JSONB       NOT NULL DEFAULT '[]'::jsonb, -- windows: [{days,from,to}]
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_menugroup_business ON menu_groups (business_id);
CREATE INDEX idx_menugroup_branch ON menu_groups (branch_id);

-- A menu group assigned to specific tables (3c.i assigned_table_ids). Empty = applies to all tables
-- in scope. Join table so a table can carry more than one group (breakfast/lunch) and scheduling
-- picks the live one.
CREATE TABLE menu_group_tables (
    menu_group_id  UUID        NOT NULL REFERENCES menu_groups(id) ON DELETE CASCADE,
    table_id       UUID        NOT NULL REFERENCES tables(id) ON DELETE CASCADE,
    PRIMARY KEY (menu_group_id, table_id)
);

CREATE TABLE categories (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    menu_group_id  UUID        NOT NULL REFERENCES menu_groups(id) ON DELETE CASCADE,
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    name           TEXT        NOT NULL,
    visible        BOOLEAN     NOT NULL DEFAULT true,
    sort_order     INT         NOT NULL DEFAULT 0,           -- guest tab order
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_category_group ON categories (menu_group_id);

-- Variation sets: required, single-choice; a variation price of NULL = "not offered" in that size.
CREATE TABLE variation_sets (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    menu_group_id  UUID        NOT NULL REFERENCES menu_groups(id) ON DELETE CASCADE,
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    name           TEXT        NOT NULL,                     -- shown once per menu, e.g. "Size"
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE variations (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    variation_set_id UUID      NOT NULL REFERENCES variation_sets(id) ON DELETE CASCADE,
    label          TEXT        NOT NULL,
    price_minor    BIGINT,                                   -- NULL = not offered in this variation
    sort_order     INT         NOT NULL DEFAULT 0
);
CREATE INDEX idx_variation_set ON variations (variation_set_id);

-- Side sets (add-ons): optional, multi-choice, shared across items in the menu group.
CREATE TABLE side_sets (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    menu_group_id  UUID        NOT NULL REFERENCES menu_groups(id) ON DELETE CASCADE,
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    name           TEXT        NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE sides (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    side_set_id    UUID        NOT NULL REFERENCES side_sets(id) ON DELETE CASCADE,
    label          TEXT        NOT NULL,
    price_minor    BIGINT      NOT NULL DEFAULT 0,
    sort_order     INT         NOT NULL DEFAULT 0
);
CREATE INDEX idx_side_set ON sides (side_set_id);

CREATE TABLE items (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    menu_group_id  UUID        NOT NULL REFERENCES menu_groups(id) ON DELETE CASCADE,
    category_id    UUID        NOT NULL REFERENCES categories(id) ON DELETE CASCADE,
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    name           TEXT        NOT NULL,
    tag            TEXT,
    description    TEXT,
    photo_url      TEXT,
    prep_minutes   INT,
    popular        BOOLEAN     NOT NULL DEFAULT false,
    status         TEXT        NOT NULL DEFAULT 'available' CHECK (status IN ('available','sold_out','hidden')),
    base_price_minor BIGINT,                                 -- used when no variation set
    variation_set_id UUID      REFERENCES variation_sets(id) ON DELETE SET NULL,
    side_set_id    UUID        REFERENCES side_sets(id) ON DELETE SET NULL,
    sort_order     INT         NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_item_group ON items (menu_group_id);
CREATE INDEX idx_item_category ON items (category_id);

-- Availability states — the kitchen 86-board, SEPARATE from the menu definition (RFC §3c.vi).
-- One row per (target_kind, target_id). The guest menu reads this live; a worker clears
-- until-expired states (auto-return).
CREATE TABLE availability_states (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id      UUID        REFERENCES branches(id) ON DELETE CASCADE,  -- NULL = all branches
    target_kind    TEXT        NOT NULL CHECK (target_kind IN ('item','variation','side')),
    target_id      UUID        NOT NULL,
    state          TEXT        NOT NULL CHECK (state IN ('available','sold_out','unavailable')),
    until          TIMESTAMPTZ,                              -- NULL = indefinite; else auto-return at
    set_by         UUID        REFERENCES users(id) ON DELETE SET NULL,
    set_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- One current state per target per branch scope.
CREATE UNIQUE INDEX uq_availability_target ON availability_states (business_id, target_kind, target_id, COALESCE(branch_id, '00000000-0000-0000-0000-000000000000'::uuid));
CREATE INDEX idx_availability_business ON availability_states (business_id);
CREATE INDEX idx_availability_until ON availability_states (until) WHERE until IS NOT NULL;

-- ---------------------------------------------------------------------------
-- Tax rules (RFC §3f.vi) — versioned; order tax_lines computed from active rules + frozen on order.
-- ---------------------------------------------------------------------------
CREATE TABLE tax_rules (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id      UUID        REFERENCES branches(id) ON DELETE CASCADE,  -- NULL = all branches
    name           TEXT        NOT NULL,
    rate_bps       INT         NOT NULL DEFAULT 0,           -- basis points (percent calc); 750 = 7.5%
    fixed_minor    BIGINT      NOT NULL DEFAULT 0,           -- fixed calc amount (minor units)
    calc           TEXT        NOT NULL CHECK (calc IN ('percent','fixed')),
    type           TEXT        NOT NULL CHECK (type IN ('on_top','included')),
    applies_to     TEXT        NOT NULL DEFAULT 'all' CHECK (applies_to IN ('all','dine_in','counter','drinks')),
    active         BOOLEAN     NOT NULL DEFAULT true,
    reg_number     TEXT,
    show_on_receipt BOOLEAN    NOT NULL DEFAULT true,
    version        INT         NOT NULL DEFAULT 1,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_taxrule_business ON tax_rules (business_id);

-- ---------------------------------------------------------------------------
-- Reference data (RFC §3j) — server-owned, served by the config module.
-- ---------------------------------------------------------------------------

-- Call reasons (3j.i) — seeded with the four defaults; admin manages from the console. Soft-delete
-- via active=false so old calls keep their reason_id.
CREATE TABLE call_reasons (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        REFERENCES businesses(id) ON DELETE CASCADE, -- NULL = platform default
    label          TEXT        NOT NULL,
    active         BOOLEAN     NOT NULL DEFAULT true,
    sort_order     INT         NOT NULL DEFAULT 0,
    is_system      BOOLEAN     NOT NULL DEFAULT false,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_callreason_business ON call_reasons (business_id);
-- platform default reasons (business_id NULL): the four from 3j.i.
INSERT INTO call_reasons (business_id, label, active, sort_order, is_system) VALUES
 (NULL, 'Order more',       true, 1, true),
 (NULL, 'Ask a question',   true, 2, true),
 (NULL, 'Extra plates',     true, 3, true),
 (NULL, 'Something else',   true, 4, true);

-- Currencies + exchange rates (§4c money/rates endpoint). NGN is base today; built multi-currency.
CREATE TABLE currencies (
    code           TEXT        PRIMARY KEY,                  -- ISO 4217, e.g. 'NGN'
    symbol         TEXT        NOT NULL,
    name           TEXT        NOT NULL,
    minor_units    INT         NOT NULL DEFAULT 2,           -- decimal places
    active         BOOLEAN     NOT NULL DEFAULT true
);
INSERT INTO currencies (code, symbol, name, minor_units, active) VALUES
 ('NGN', '₦',  'Nigerian Naira',    2, true),
 ('USD', '$',  'US Dollar',         2, false),
 ('GBP', '£',  'Pound Sterling',    2, false);

-- Exchange rates to the platform base (NGN). rate = minor(base) per 1 minor(code). base→base = 1.
CREATE TABLE exchange_rates (
    base_code      TEXT        NOT NULL REFERENCES currencies(code),
    quote_code     TEXT        NOT NULL REFERENCES currencies(code),
    rate_ppm       BIGINT      NOT NULL,                     -- rate × 1e6 (parts per million), integer math
    as_of          TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (base_code, quote_code)
);
INSERT INTO exchange_rates (base_code, quote_code, rate_ppm) VALUES
 ('NGN', 'NGN', 1000000),
 ('USD', 'NGN', 1600000000),   -- 1 USD ≈ 1600 NGN (seed; refreshed by a job later)
 ('GBP', 'NGN', 2050000000);   -- 1 GBP ≈ 2050 NGN (seed)

-- Restaurant types (3j) — drives business onboarding + cuisine grouping.
CREATE TABLE restaurant_types (
    code           TEXT        PRIMARY KEY,
    label          TEXT        NOT NULL,
    sort_order     INT         NOT NULL DEFAULT 0,
    active         BOOLEAN     NOT NULL DEFAULT true
);
INSERT INTO restaurant_types (code, label, sort_order) VALUES
 ('restaurant',   'Restaurant',        1),
 ('fast_food',    'Fast food / QSR',   2),
 ('cafe',         'Café',              3),
 ('bar',          'Bar / Lounge',      4),
 ('bakery',       'Bakery',            5),
 ('food_truck',   'Food truck',        6);

-- Nigerian geo (36 states + FCT). LGAs omitted from the seed (large); the config module exposes the
-- state list now and LGAs land as a data-load migration when the admin screens need them.
CREATE TABLE geo_states (
    code           TEXT        PRIMARY KEY,                  -- e.g. 'LA'
    name           TEXT        NOT NULL,                     -- 'Lagos'
    sort_order     INT         NOT NULL DEFAULT 0
);
INSERT INTO geo_states (code, name, sort_order) VALUES
 ('AB','Abia',1),('AD','Adamawa',2),('AK','Akwa Ibom',3),('AN','Anambra',4),('BA','Bauchi',5),
 ('BY','Bayelsa',6),('BE','Benue',7),('BO','Borno',8),('CR','Cross River',9),('DE','Delta',10),
 ('EB','Ebonyi',11),('ED','Edo',12),('EK','Ekiti',13),('EN','Enugu',14),('FC','FCT - Abuja',15),
 ('GO','Gombe',16),('IM','Imo',17),('JI','Jigawa',18),('KD','Kaduna',19),('KN','Kano',20),
 ('KT','Katsina',21),('KE','Kebbi',22),('KO','Kogi',23),('KW','Kwara',24),('LA','Lagos',25),
 ('NA','Nasarawa',26),('NI','Niger',27),('OG','Ogun',28),('ON','Ondo',29),('OS','Osun',30),
 ('OY','Oyo',31),('PL','Plateau',32),('RI','Rivers',33),('SO','Sokoto',34),('TA','Taraba',35),
 ('YO','Yobe',36),('ZA','Zamfara',37);

-- GAP 7 (stations) + GAP 8/11 (shift hand-off + break duration).
--
-- Stations: the kitchen "Stations right now" view needs a real stations concept. tickets.station_id
-- has existed since 000004 but referenced nothing; this adds the stations table it points at and the
-- FK, so a ticket can be routed to a named station (Grill, Fryer, …) and the kitchen can group by it.
CREATE TABLE stations (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id      UUID        NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    name           TEXT        NOT NULL,                   -- 'Grill', 'Fryer', 'Cold', 'Pass'
    sort_order     INT         NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_stations_branch ON stations(branch_id);

-- Now that stations exist, tie tickets.station_id to them. ON DELETE SET NULL so deleting a station
-- leaves its tickets unassigned rather than cascading away real kitchen history.
ALTER TABLE tickets
    ADD CONSTRAINT tickets_station_id_fkey
    FOREIGN KEY (station_id) REFERENCES stations(id) ON DELETE SET NULL;

-- GAP 11: a break carries a planned duration (minutes) so the waiter UI can show a real countdown
-- ("back in 15 min") instead of only "on break since …". Nullable: an open-ended "until I'm back"
-- break stores NULL.
ALTER TABLE shifts ADD COLUMN break_minutes INT;

-- GAP 8: end-of-shift hand-off. cover_user_id already covers the *break* case (someone watches your
-- tables while you step away). handover_user_id is the distinct end-of-shift transfer target — who
-- inherited your open tables/calls when you clocked out — recorded for the "9 tables handed to Amaka"
-- summary and so the floor knows who owns those tables now.
ALTER TABLE shifts ADD COLUMN handover_user_id UUID REFERENCES users(id) ON DELETE SET NULL;

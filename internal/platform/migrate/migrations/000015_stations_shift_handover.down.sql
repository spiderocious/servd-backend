ALTER TABLE shifts DROP COLUMN IF EXISTS handover_user_id;
ALTER TABLE shifts DROP COLUMN IF EXISTS break_minutes;

ALTER TABLE tickets DROP CONSTRAINT IF EXISTS tickets_station_id_fkey;

DROP INDEX IF EXISTS idx_stations_branch;
DROP TABLE IF EXISTS stations;

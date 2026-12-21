UPDATE export_jobs SET status = 'failed' WHERE status = 'cancelled';
ALTER TABLE export_jobs DROP CONSTRAINT export_jobs_status_check;
ALTER TABLE export_jobs ADD CONSTRAINT export_jobs_status_check
    CHECK (status IN ('queued','processing','ready','failed'));
ALTER TABLE export_jobs DROP COLUMN progress, DROP COLUMN stage;

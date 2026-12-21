-- note-2 #37: export progress + cancellation. `stage` + `progress` let the client show a progress bar
-- and a status line (retrieving → processing → generating → finalizing); status gains 'cancelled' so an
-- owner can abort a queued/processing export (the worker then skips/abandons it).
ALTER TABLE export_jobs
    ADD COLUMN stage    TEXT     NOT NULL DEFAULT 'queued',
    ADD COLUMN progress SMALLINT NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100);

ALTER TABLE export_jobs DROP CONSTRAINT export_jobs_status_check;
ALTER TABLE export_jobs ADD CONSTRAINT export_jobs_status_check
    CHECK (status IN ('queued','processing','ready','failed','cancelled'));

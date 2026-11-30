-- Soft-delete marker for projects. A delete request flips this flag and
-- tombstones the unique name/slug/key immediately; a background cleaner then
-- removes the project's rows in bounded batches before dropping the row. Until
-- then the project stays hidden from lists, storage and ingestion, so deleting
-- a project with millions of events never blocks the request or other tenants.
ALTER TABLE projects ADD COLUMN deleting INTEGER NOT NULL DEFAULT 0;

-- Source maps are stored gzip-compressed (base64 in content) with the
-- compressed size recorded separately; last_used_at drives retention by
-- age since last use (falling back to upload time for older rows).
-- project_retention_overrides gains source-map and check-in windows.
ALTER TABLE source_maps ADD COLUMN content_encoding TEXT NOT NULL DEFAULT '';
ALTER TABLE source_maps ADD COLUMN compressed_size INTEGER NOT NULL DEFAULT 0;
ALTER TABLE source_maps ADD COLUMN last_used_at TEXT NOT NULL DEFAULT '';
ALTER TABLE project_retention_overrides ADD COLUMN source_maps_days INTEGER;
ALTER TABLE project_retention_overrides ADD COLUMN check_ins_days INTEGER;

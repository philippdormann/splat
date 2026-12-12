ALTER TABLE source_maps ADD COLUMN IF NOT EXISTS content_encoding TEXT NOT NULL DEFAULT '';
ALTER TABLE source_maps ADD COLUMN IF NOT EXISTS compressed_size INTEGER NOT NULL DEFAULT 0;
ALTER TABLE source_maps ADD COLUMN IF NOT EXISTS last_used_at TEXT NOT NULL DEFAULT '';
ALTER TABLE project_retention_overrides ADD COLUMN IF NOT EXISTS source_maps_days INTEGER;
ALTER TABLE project_retention_overrides ADD COLUMN IF NOT EXISTS check_ins_days INTEGER;

-- Per-project issue-template overrides for the linked forge repository.
-- Empty values inherit the instance-level template (stored as one JSON blob
-- under instance_settings/forge_issue_template). Labels are appended to the
-- instance labels; title_prefix/footer replace the instance values when set.
ALTER TABLE project_repos ADD COLUMN IF NOT EXISTS labels TEXT NOT NULL DEFAULT '[]';
ALTER TABLE project_repos ADD COLUMN IF NOT EXISTS title_prefix TEXT NOT NULL DEFAULT '';
ALTER TABLE project_repos ADD COLUMN IF NOT EXISTS footer TEXT NOT NULL DEFAULT '';

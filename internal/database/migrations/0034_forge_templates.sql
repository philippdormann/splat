-- Per-project issue-template overrides for the linked forge repository.
-- Empty values inherit the instance-level template (stored as one JSON blob
-- under instance_settings/forge_issue_template). Labels are appended to the
-- instance labels; title_prefix/footer replace the instance values when set.
ALTER TABLE project_repos ADD COLUMN labels TEXT NOT NULL DEFAULT '[]';
ALTER TABLE project_repos ADD COLUMN title_prefix TEXT NOT NULL DEFAULT '';
ALTER TABLE project_repos ADD COLUMN footer TEXT NOT NULL DEFAULT '';

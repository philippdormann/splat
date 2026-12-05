-- Server-side default landing view per scope/project. A view marked default is
-- applied on first load when the user has no personal localStorage default.
ALTER TABLE saved_views ADD COLUMN is_default INTEGER NOT NULL DEFAULT 0;

CREATE INDEX idx_saved_views_default ON saved_views(scope, COALESCE(project_id, 0), is_default);
-- Long span descriptions (SQL statements, URLs) repeat across spans. Store
-- each distinct value once per project and reference it from the spans that
-- use it. Short (<64 byte) and one-off values stay inline in spans.description
-- so high-cardinality text cannot fill the dedupe table.
CREATE TABLE IF NOT EXISTS span_descriptions (
    id BIGSERIAL PRIMARY KEY,
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    description TEXT NOT NULL,
    UNIQUE (project_id, description)
);
CREATE INDEX IF NOT EXISTS idx_span_descriptions_project ON span_descriptions(project_id);

ALTER TABLE spans ADD COLUMN IF NOT EXISTS description_id BIGINT REFERENCES span_descriptions(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_spans_description_id ON spans(description_id);

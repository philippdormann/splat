-- Long span descriptions (SQL statements, URLs) repeat across spans. Store
-- each distinct value once per project and reference it from the spans that
-- use it. Short (<64 byte) and one-off values stay inline in spans.description
-- so high-cardinality text cannot fill the dedupe table.
CREATE TABLE span_descriptions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    description TEXT NOT NULL,
    UNIQUE (project_id, description)
);
CREATE INDEX idx_span_descriptions_project ON span_descriptions(project_id);

ALTER TABLE spans ADD COLUMN description_id INTEGER REFERENCES span_descriptions(id) ON DELETE SET NULL;
CREATE INDEX idx_spans_description_id ON spans(description_id);

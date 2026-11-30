-- Streamed v2 spans carry their SDK name; store the language on the
-- reassembled transaction like a static transaction event would.
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS platform TEXT NOT NULL DEFAULT '';

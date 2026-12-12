ALTER TABLE transactions ADD COLUMN IF NOT EXISTS op TEXT NOT NULL DEFAULT '';
UPDATE transactions SET op = COALESCE((SELECT s.op FROM spans s WHERE s.transaction_id = transactions.id AND (s.parent_span_id = '' OR s.parent_span_id = s.span_id) ORDER BY s.id LIMIT 1), '');

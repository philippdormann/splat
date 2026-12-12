-- Root operation of each transaction (http.server, queue.process, ...),
-- stored on the transaction row so Performance can split web requests
-- from background jobs without joining spans. Backfilled from each
-- transaction's root span (parentless, or self-parented segment roots).
ALTER TABLE transactions ADD COLUMN op TEXT NOT NULL DEFAULT '';
UPDATE transactions SET op = COALESCE((SELECT s.op FROM spans s WHERE s.transaction_id = transactions.id AND (s.parent_span_id = '' OR s.parent_span_id = s.span_id) ORDER BY s.id LIMIT 1), '');

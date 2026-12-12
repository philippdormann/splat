-- Per-event alert trigger: a rule with notify_new_event fires on every
-- ingested event (error events and user feedback alike), not only on
-- new/reopened/threshold transitions. Off by default: it can be noisy.
ALTER TABLE notification_rules ADD COLUMN notify_new_event INTEGER NOT NULL DEFAULT 0;

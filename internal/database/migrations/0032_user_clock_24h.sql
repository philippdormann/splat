-- Per-user clock format. NULL means "follow the viewer's language/locale"
-- (Intl hour12 in the SPA); TRUE/FALSE pin 24-hour/12-hour explicitly.
ALTER TABLE users ADD COLUMN clock_24h BOOLEAN;

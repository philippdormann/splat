-- Resolve-in-next-release pin kind: whether the resolved_in_release pin
-- came from a "resolve in next release" (pin to the issue's then-current
-- release) rather than a named-release pin, so statusDetails.inNextRelease
-- can be reported faithfully. Existing pins keep the default (named/plain).
ALTER TABLE issues ADD COLUMN resolved_in_next_release INTEGER NOT NULL DEFAULT 0;

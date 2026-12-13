-- The timeout of an Operation counts the time in which the reconciler worked on
-- it, not the time since it started. last_attempt_at is when a pass last worked on
-- it, and active_ms is the sum so far. An Operation that runs during the upgrade
-- starts at 0. An older build ignores both columns.
ALTER TABLE operations ADD COLUMN last_attempt_at timestamptz;
ALTER TABLE operations ADD COLUMN active_ms bigint NOT NULL DEFAULT 0;

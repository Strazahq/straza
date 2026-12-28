-- Downgrade: an older server counts no approved requests by tool, so their
-- rows and the column go. Every other count and the position stay, and the
-- older server counts on from there. A later move up counts the last 62
-- days again.
ALTER TABLE audit_hourly_cursor DROP COLUMN approved_seq;
DELETE FROM audit_hourly WHERE kind IN ('approved', 'approved.rest');

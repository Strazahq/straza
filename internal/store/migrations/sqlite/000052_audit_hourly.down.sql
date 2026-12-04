-- Downgrade: an older server keeps no hourly counts, so both tables go. The
-- counts are derived from the trail, which keeps every record.
DROP TABLE audit_hourly_cursor;
DROP TABLE audit_hourly;

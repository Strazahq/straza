-- audit_hourly gains the kind approved: one row per hour, app and tool, with
-- how many requests for the tool a person approved. The hours counted so far
-- hold no such row, so both tables are emptied, and strazad counts the
-- records of the last 62 days again in the background.
-- approved_seq is the last record whose approved requests are in the rows,
-- and the check holds it equal to seq. A strazad of an older release writes
-- seq alone, so the database refuses its write and no record is counted
-- without its approved requests. See the postgres twin.
DROP TABLE audit_hourly_cursor;
CREATE TABLE audit_hourly_cursor (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    seq INTEGER NOT NULL,
    holds TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    approved_seq INTEGER NOT NULL,
    CONSTRAINT audit_hourly_cursor_approved_check CHECK (approved_seq = seq)
);
DELETE FROM audit_hourly;

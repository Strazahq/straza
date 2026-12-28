-- audit_hourly gains the kind approved: one row per hour, app and tool, with
-- how many requests for the tool a person approved. The hours counted so far
-- hold no such row, so both tables are emptied, and strazad counts the
-- records of the last 62 days again in the background.
-- approved_seq is the last record whose approved requests are in the rows,
-- and the check holds it equal to seq. A strazad of an older release that
-- runs beside this one writes seq alone, so the database refuses its write
-- and no record is counted without its approved requests. Its reads work.
-- The cursor's table is dropped first, which waits for a write of that
-- older strazad, and no other can start one before this step commits. See
-- the sqlite twin.
DROP TABLE audit_hourly_cursor;
CREATE TABLE audit_hourly_cursor (
    id integer PRIMARY KEY CHECK (id = 1),
    seq bigint NOT NULL,
    holds text NOT NULL,
    updated_at timestamptz NOT NULL,
    approved_seq bigint NOT NULL,
    CONSTRAINT audit_hourly_cursor_approved_check CHECK (approved_seq = seq)
);
TRUNCATE audit_hourly;

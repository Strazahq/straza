-- Downgrade: an older server counts no approved requests by tool, so their
-- rows and the column go. Every other count and the position stay, and the
-- older server counts on from there. A later move up counts the last 62
-- days again. SQLite drops no column that a check of the table names, so the
-- cursor's table is made again without it.
CREATE TABLE audit_hourly_cursor_old (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    seq INTEGER NOT NULL,
    holds TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
INSERT INTO audit_hourly_cursor_old (id, seq, holds, updated_at) SELECT id, seq, holds, updated_at FROM audit_hourly_cursor;
DROP TABLE audit_hourly_cursor;
ALTER TABLE audit_hourly_cursor_old RENAME TO audit_hourly_cursor;
DELETE FROM audit_hourly WHERE kind IN ('approved', 'approved.rest');

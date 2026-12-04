-- audit_hourly counts the audit trail per hour: one row per kind, hour, app,
-- tool and outcome, with the count and the seq of the newest record in it.
-- The rows are derived from the trail, so they can be dropped and counted
-- again from it. A job that follows the chain keeps them. hour is fixed-width
-- text, so text order is time order. audit_hourly_cursor is that job's one
-- row: seq is the last record it counted, and holds are the approval holds
-- still open at that record. No statement here reads ce as JSON.
CREATE TABLE audit_hourly (
    kind TEXT NOT NULL,
    hour TEXT NOT NULL,
    app TEXT NOT NULL,
    tool TEXT NOT NULL,
    outcome TEXT NOT NULL,
    n INTEGER NOT NULL,
    last_seq INTEGER NOT NULL,
    PRIMARY KEY (kind, hour, app, tool, outcome)
);
CREATE TABLE audit_hourly_cursor (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    seq INTEGER NOT NULL,
    holds TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

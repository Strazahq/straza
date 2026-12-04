-- audit_hourly counts the audit trail per hour: one row per kind, hour, app,
-- tool and outcome, with the count and the seq of the newest record in it.
-- The rows are derived from the trail, so they can be dropped and counted
-- again from it. A job that follows the chain keeps them.
-- audit_hourly_cursor is that job's one row: seq is the last record it
-- counted, and holds are the approval holds still open at that record.
-- No statement here reads ce as JSON.
CREATE TABLE audit_hourly (
    kind text NOT NULL,
    hour timestamptz NOT NULL,
    app text NOT NULL,
    tool text NOT NULL,
    outcome text NOT NULL,
    n bigint NOT NULL,
    last_seq bigint NOT NULL,
    PRIMARY KEY (kind, hour, app, tool, outcome)
);
CREATE TABLE audit_hourly_cursor (
    id integer PRIMARY KEY CHECK (id = 1),
    seq bigint NOT NULL,
    holds text NOT NULL,
    updated_at timestamptz NOT NULL
);

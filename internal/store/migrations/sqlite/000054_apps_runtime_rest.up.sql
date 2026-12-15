-- A server may be of the runtime kind rest, whose tools are requests to a
-- REST API that the server's manifest describes. SQLite cannot change a
-- check in place, so the table is rebuilt. The migration runner switches
-- foreign keys off for the rebuild, so the drop does not cascade into the
-- access rows, credential rows and object lists, and checks every key after
-- it.
CREATE TABLE apps_new (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    version TEXT NOT NULL DEFAULT '',
    manifest TEXT NOT NULL DEFAULT '{}',
    runtime_kind TEXT NOT NULL CHECK (runtime_kind IN ('oci', 'command', 'remote', 'rest')),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'starting', 'running', 'degraded', 'stopped', 'failed')),
    source TEXT NOT NULL DEFAULT 'api' CHECK (source IN ('api', 'gitops', 'registry')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    deleted_at TEXT,
    admin_role_id TEXT
);
INSERT INTO apps_new (id, name, version, manifest, runtime_kind, status, source, created_at, updated_at, deleted_at, admin_role_id)
    SELECT id, name, version, manifest, runtime_kind, status, source, created_at, updated_at, deleted_at, admin_role_id FROM apps;
DROP TABLE apps;
ALTER TABLE apps_new RENAME TO apps;
CREATE INDEX idx_apps_admin_role ON apps(admin_role_id);

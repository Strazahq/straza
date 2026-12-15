-- Downgrade: the schema below this migration knows no server of the runtime
-- kind rest, so every rest server, a removed one included, is deleted with
-- what the removal of a server deletes: its access rows, credential rows,
-- object list and objects, and its admin role and the roles it owns, with
-- their memberships, edges, access rows and pack bindings. The step deletes
-- them and does not fail on them, because a down step that failed part way
-- would leave the database marked dirty. Each delete is written out, children
-- first, because foreign keys are off while a migration runs, and the table
-- is then rebuilt as in the move up.
DELETE FROM objects WHERE app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest');
DELETE FROM object_lists WHERE app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest');
DELETE FROM credentials WHERE app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest');
DELETE FROM tool_bindings WHERE app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest')
    OR role_id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR role_id IN (SELECT id FROM roles WHERE owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest'));
DELETE FROM role_assignments WHERE role_id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR role_id IN (SELECT id FROM roles WHERE owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest'));
DELETE FROM role_implications WHERE role_id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR role_id IN (SELECT id FROM roles WHERE owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest'))
    OR implies_role_id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR implies_role_id IN (SELECT id FROM roles WHERE owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest'));
DELETE FROM pack_bindings WHERE role_id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR role_id IN (SELECT id FROM roles WHERE owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest'));
DELETE FROM roles WHERE id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest');
DELETE FROM apps WHERE runtime_kind = 'rest';
CREATE TABLE apps_new (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    version TEXT NOT NULL DEFAULT '',
    manifest TEXT NOT NULL DEFAULT '{}',
    runtime_kind TEXT NOT NULL CHECK (runtime_kind IN ('oci', 'command', 'remote')),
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

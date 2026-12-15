-- Downgrade: the schema below this migration knows no kind service_token, so
-- those rows are static again, and the unique index and the wider check go.
-- The duplicates the move up deleted do not come back. The table is rebuilt
-- as in the move up, with the check of 000038.
--
-- A server's or a role's row whose kind its server's stored manifest no
-- longer names is deleted first: a service_token row on a server of another
-- kind, and a static row on a service_token server. The build at this
-- migration refuses to send such a row, so no usable secret is lost, and
-- the schema below cannot say what the row was stored for, so a later move
-- up would hand it to the kind it was not stored for. A static row on a
-- server of any other kind stays. A manifest that is not JSON names no kind.
DELETE FROM credentials WHERE scope IN ('app', 'role') AND (
    (kind = 'service_token' AND app_id NOT IN (SELECT id FROM apps
        WHERE CASE WHEN json_valid(manifest) THEN json_extract(manifest, '$.straza.credential.kind') END = 'service_token'))
    OR (kind = 'static' AND app_id IN (SELECT id FROM apps
        WHERE CASE WHEN json_valid(manifest) THEN json_extract(manifest, '$.straza.credential.kind') END = 'service_token')));
UPDATE credentials SET kind = 'static' WHERE kind = 'service_token';
DROP INDEX idx_credentials_owner;
CREATE TABLE credentials_new (
    id TEXT PRIMARY KEY,
    app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    scope TEXT NOT NULL CHECK (scope IN ('role', 'user', 'app', 'listing')),
    owner_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('static', 'oauth', 'token')),
    enc_payload BLOB NOT NULL,
    oauth_meta TEXT NOT NULL DEFAULT '{}',
    rotated_at TEXT,
    created_at TEXT NOT NULL
);
INSERT INTO credentials_new (id, app_id, scope, owner_id, kind, enc_payload, oauth_meta, rotated_at, created_at)
    SELECT id, app_id, scope, owner_id, kind, enc_payload, oauth_meta, rotated_at, created_at FROM credentials;
DROP TABLE credentials;
ALTER TABLE credentials_new RENAME TO credentials;
CREATE INDEX idx_credentials_app ON credentials(app_id);

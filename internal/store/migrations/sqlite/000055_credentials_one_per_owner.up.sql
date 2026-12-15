-- One stored secret for each owner, and a kind that says what a server's or
-- a role's row was stored for.
--
-- Two writes at once could store two rows of one app, scope and owner. The
-- row written last is what the admin typed last, because a replace rotated
-- the older row, so each owner keeps the row with the latest rotation or
-- creation time, then the latest creation time, then the greatest id. A
-- time is stored as UTC text in one of two forms: the text every release
-- up to 2.4.0 wrote, which drops trailing zeros, and the fixed-width text
-- of today. Both share their first 19 characters, the time to the second,
-- so each time is compared by those, and then by the fraction after them
-- as a number, which does not depend on how many digits the text holds.
DELETE FROM credentials WHERE id IN (
    SELECT id FROM (
        SELECT id, row_number() OVER (
            PARTITION BY app_id, scope, owner_id
            ORDER BY substr(coalesce(rotated_at, created_at), 1, 19) DESC,
                CAST('0' || substr(coalesce(rotated_at, created_at), 20) AS REAL) DESC,
                substr(created_at, 1, 19) DESC, CAST('0' || substr(created_at, 20) AS REAL) DESC,
                id DESC) AS n
        FROM credentials)
    WHERE n > 1);

-- The kind check gains service_token. sqlite cannot widen a check in place,
-- so the table is rebuilt as 000038 did, with foreign keys off for the run.
-- The rebuild keeps ids and rows, and the index is created again because
-- DROP TABLE takes it along.
CREATE TABLE credentials_new (
    id TEXT PRIMARY KEY,
    app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    scope TEXT NOT NULL CHECK (scope IN ('role', 'user', 'app', 'listing')),
    owner_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('static', 'oauth', 'token', 'service_token')),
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

-- A server's or a role's row on a server whose stored manifest has the
-- credential kind service_token is traded at the token address and never
-- sent as it is, so it takes that kind. A manifest that is not JSON names
-- no kind.
UPDATE credentials SET kind = 'service_token'
    WHERE scope IN ('app', 'role') AND kind = 'static'
    AND app_id IN (SELECT id FROM apps
        WHERE CASE WHEN json_valid(manifest) THEN json_extract(manifest, '$.straza.credential.kind') END = 'service_token');

-- One row for each owner from here on.
CREATE UNIQUE INDEX idx_credentials_owner ON credentials (app_id, scope, owner_id);

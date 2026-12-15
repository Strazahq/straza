-- One stored secret for each owner, and a kind that says what a server's or
-- a role's row was stored for. See the sqlite twin for the reasons.

-- The lock keeps an older strazad from writing a row between the delete of
-- the duplicates and the unique index, which would fail the step.
LOCK TABLE credentials IN SHARE ROW EXCLUSIVE MODE;
DELETE FROM credentials WHERE id IN (
    SELECT id FROM (
        SELECT id, row_number() OVER (
            PARTITION BY app_id, scope, owner_id
            ORDER BY coalesce(rotated_at, created_at) DESC, created_at DESC, id DESC) AS n
        FROM credentials) ranked
    WHERE n > 1);
ALTER TABLE credentials DROP CONSTRAINT credentials_kind_check;
ALTER TABLE credentials ADD CONSTRAINT credentials_kind_check CHECK (kind IN ('static', 'oauth', 'token', 'service_token'));
UPDATE credentials SET kind = 'service_token'
    WHERE scope IN ('app', 'role') AND kind = 'static'
    AND app_id IN (SELECT id FROM apps WHERE manifest #>> '{straza,credential,kind}' = 'service_token');
CREATE UNIQUE INDEX idx_credentials_owner ON credentials (app_id, scope, owner_id);

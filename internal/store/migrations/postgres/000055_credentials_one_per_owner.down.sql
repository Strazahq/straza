-- Downgrade: the schema below this migration knows no kind service_token, so
-- those rows are static again, and the unique index and the wider check go.
-- The duplicates the move up deleted do not come back.
--
-- A server's or a role's row whose kind its server's stored manifest no
-- longer names is deleted first: a service_token row on a server of another
-- kind, and a static row on a service_token server. The build at this
-- migration refuses to send such a row, so no usable secret is lost, and
-- the schema below cannot say what the row was stored for, so a later move
-- up would hand it to the kind it was not stored for. A static row on a
-- server of any other kind stays.
DELETE FROM credentials WHERE scope IN ('app', 'role') AND (
    (kind = 'service_token' AND app_id NOT IN (SELECT id FROM apps WHERE manifest #>> '{straza,credential,kind}' = 'service_token'))
    OR (kind = 'static' AND app_id IN (SELECT id FROM apps WHERE manifest #>> '{straza,credential,kind}' = 'service_token')));
UPDATE credentials SET kind = 'static' WHERE kind = 'service_token';
DROP INDEX idx_credentials_owner;
ALTER TABLE credentials DROP CONSTRAINT credentials_kind_check;
ALTER TABLE credentials ADD CONSTRAINT credentials_kind_check CHECK (kind IN ('static', 'oauth', 'token'));

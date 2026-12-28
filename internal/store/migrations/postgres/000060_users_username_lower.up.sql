-- The index of the lookup of a user by username in any upper and lower
-- case, which every sign-in and every SCIM create runs. It is not unique,
-- because an older strazad could store two names that differ only in case,
-- and such a pair must not stop the upgrade.
CREATE INDEX idx_users_username_lower ON users (lower(username));

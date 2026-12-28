-- Downgrade: an older server never looks a user up in any case, so the index
-- goes and nothing else changes.
DROP INDEX idx_users_username_lower;

-- Downgrade: an older server ignores the token id, so the column goes. A
-- token that a renewal replaced works again until it expires.
ALTER TABLE approver_devices DROP COLUMN token_id;

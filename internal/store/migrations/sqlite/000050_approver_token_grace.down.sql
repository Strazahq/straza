-- Downgrade: an older server accepts the current token alone, so the column
-- goes. A token that a renewal replaced is refused at once again, and a
-- device whose answer with a new token was lost renews with its key.
ALTER TABLE approver_devices DROP COLUMN prev_token_id;

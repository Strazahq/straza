-- prev_token_id is the id of the approver token that token_id replaced, the
-- last one the device showed it holds. The server accepts it as well until
-- the device first uses token_id, so a device whose answer with a new token
-- was lost goes on with the token it holds. A renewal with the device key
-- while it is set leaves it as it is. Empty when there is none. See the
-- sqlite twin.
ALTER TABLE approver_devices ADD COLUMN prev_token_id text DEFAULT ''::text NOT NULL;

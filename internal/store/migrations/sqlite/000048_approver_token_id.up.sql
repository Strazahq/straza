-- token_id is the id of the approver token the device was given last, at
-- enroll or at a renewal. The server accepts no other token of the device,
-- so a renewal ends the token it replaced. Empty accepts any token of the
-- device: a device enrolled before this column keeps working until its
-- next renewal writes the id.
ALTER TABLE approver_devices ADD COLUMN token_id TEXT NOT NULL DEFAULT '';

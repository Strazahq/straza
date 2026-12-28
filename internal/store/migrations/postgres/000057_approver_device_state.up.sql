-- state says whether an approver device may approve. A device enrolled
-- while its person has a phone that can confirm one is pending until that
-- phone allows it. A denied or cancelled one is ended: it can do nothing,
-- and its row holds the person's one waiting place until 15 minutes after
-- it was enrolled. Every device enrolled before this column reads allowed.
-- See the sqlite twin.
ALTER TABLE approver_devices ADD COLUMN state text DEFAULT 'allowed'::text NOT NULL
    CONSTRAINT approver_devices_state_check CHECK (state IN ('allowed', 'pending', 'ended'));

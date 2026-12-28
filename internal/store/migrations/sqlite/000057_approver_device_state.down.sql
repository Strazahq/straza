-- Downgrade: an older server reads no state and would take a waiting device
-- for one that may approve. So the pending and the ended rows go first, and
-- then the column. Such a device pairs again under the older server.
DELETE FROM approver_devices WHERE state <> 'allowed';
ALTER TABLE approver_devices DROP COLUMN state;

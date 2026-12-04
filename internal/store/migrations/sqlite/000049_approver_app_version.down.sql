-- Downgrade: an older server neither reads nor writes the reported app, so
-- the columns go. The device list then shows no app until a device reports
-- it again under a server that has the columns.
ALTER TABLE approver_devices DROP COLUMN app_build;
ALTER TABLE approver_devices DROP COLUMN app_version;

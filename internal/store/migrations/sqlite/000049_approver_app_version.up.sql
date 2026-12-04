-- app_version and app_build are the approver app's version name and build
-- number that the device reported last, for the device list. Empty and 0
-- mean that the device reported none, as a browser and an app older than
-- the version headers do.
ALTER TABLE approver_devices ADD COLUMN app_version TEXT NOT NULL DEFAULT '';
ALTER TABLE approver_devices ADD COLUMN app_build INTEGER NOT NULL DEFAULT 0;

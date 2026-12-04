-- app_version and app_build are the approver app's version name and build
-- number that the device reported last, for the device list. Empty and 0
-- mean that the device reported none, as a browser and an app older than
-- the version headers do. See the sqlite twin.
ALTER TABLE approver_devices ADD COLUMN app_version text DEFAULT ''::text NOT NULL;
ALTER TABLE approver_devices ADD COLUMN app_build integer DEFAULT 0 NOT NULL;

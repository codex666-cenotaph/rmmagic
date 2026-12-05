-- Restarts requested from the dashboard (os_update jobs with ACTION=reboot).
-- last_reboot_at is when the last one was carried out; the worker rescans
-- the device once it is back (rescan_at).
ALTER TABLE device_os_status ADD COLUMN last_reboot_at timestamptz;

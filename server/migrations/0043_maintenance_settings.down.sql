DROP TABLE IF EXISTS device_maintenance_settings;
DROP FUNCTION IF EXISTS agent_versions_in_use();
REVOKE DELETE ON agent_releases FROM rmm_app;
DROP TABLE IF EXISTS agent_release_settings;

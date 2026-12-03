-- Image versions pinned per cloud tenant. A tenant keeps the images it was
-- provisioned (or last upgraded) with: redeploy, move, copy and restore use
-- them, and only the 'upgrade' action moves a tenant to the images in
-- cloud_settings. The digest is what actually ran (recorded after each
-- deploy), so a moving tag like ':latest' still recreates the same image.
--
-- The same facts live on the server in <data_path>/rmmagic-tenant.json
-- (the manifest), which travels with moves, copies and backups and lets a
-- server's stacks be imported again (e.g. after a host is decommissioned
-- and added back). manifest_at: when the agent last wrote it.
ALTER TABLE cloud_tenants
    ADD COLUMN IF NOT EXISTS nextcloud_image   text,
    ADD COLUMN IF NOT EXISTS onlyoffice_image  text,
    ADD COLUMN IF NOT EXISTS db_image          text,
    ADD COLUMN IF NOT EXISTS nextcloud_digest  text,
    ADD COLUMN IF NOT EXISTS onlyoffice_digest text,
    ADD COLUMN IF NOT EXISTS db_digest         text,
    ADD COLUMN IF NOT EXISTS manifest_at       timestamptz;

-- Existing tenants: the images their last deploy most likely used are the
-- current settings (or the defaults when none were saved).
UPDATE cloud_tenants t SET
    nextcloud_image  = COALESCE(s.nextcloud_image, 'nextcloud:28-apache'),
    onlyoffice_image = COALESCE(s.onlyoffice_image, 'ghcr.io/euro-office/documentserver:latest'),
    db_image         = COALESCE(s.db_image, 'mariadb:10.11')
FROM (SELECT tenants.id AS tid, cs.nextcloud_image, cs.onlyoffice_image, cs.db_image
      FROM tenants LEFT JOIN cloud_settings cs ON cs.tenant_id = tenants.id) s
WHERE s.tid = t.tenant_id AND t.nextcloud_image IS NULL;

ALTER TABLE cloud_tenants
    ALTER COLUMN nextcloud_image SET NOT NULL,
    ALTER COLUMN onlyoffice_image SET NOT NULL,
    ALTER COLUMN db_image SET NOT NULL;

-- Task actions: write a tenant's manifest (back-fill), find stacks on a
-- server's disk (import).
ALTER TABLE cloud_tasks DROP CONSTRAINT IF EXISTS cloud_tasks_action_check;
ALTER TABLE cloud_tasks ADD CONSTRAINT cloud_tasks_action_check
    CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                      'provision', 'start', 'stop', 'deprovision',
                      'migrate_prepare', 'migrate_sync', 'migrate_final', 'migrate_finalize',
                      'migrate_rollback', 'migrate_revoke', 'migrate_remove_source',
                      'backup', 'backup_check', 'restore',
                      'upgrade', 'manifest', 'discover'));

-- Discovery prints a stack's secrets once; the server seals them and then
-- removes those lines from the stored output (only the output column).
GRANT UPDATE (output) ON job_outputs TO rmm_app;

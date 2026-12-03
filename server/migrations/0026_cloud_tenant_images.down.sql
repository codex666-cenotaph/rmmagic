REVOKE UPDATE (output) ON job_outputs FROM rmm_app;
DELETE FROM cloud_tasks WHERE action IN ('upgrade', 'manifest', 'discover');
ALTER TABLE cloud_tasks DROP CONSTRAINT IF EXISTS cloud_tasks_action_check;
ALTER TABLE cloud_tasks ADD CONSTRAINT cloud_tasks_action_check
    CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                      'provision', 'start', 'stop', 'deprovision',
                      'migrate_prepare', 'migrate_sync', 'migrate_final', 'migrate_finalize',
                      'migrate_rollback', 'migrate_revoke', 'migrate_remove_source',
                      'backup', 'backup_check', 'restore'));
ALTER TABLE cloud_tenants
    DROP COLUMN IF EXISTS nextcloud_image, DROP COLUMN IF EXISTS onlyoffice_image, DROP COLUMN IF EXISTS db_image,
    DROP COLUMN IF EXISTS nextcloud_digest, DROP COLUMN IF EXISTS onlyoffice_digest, DROP COLUMN IF EXISTS db_digest,
    DROP COLUMN IF EXISTS manifest_at;

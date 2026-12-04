DELETE FROM cloud_tasks WHERE action IN ('proxy_sync', 'reconfigure');
ALTER TABLE cloud_tenants DROP COLUMN IF EXISTS access_hash;
ALTER TABLE cloud_tasks DROP CONSTRAINT IF EXISTS cloud_tasks_action_check;
ALTER TABLE cloud_tasks ADD CONSTRAINT cloud_tasks_action_check
    CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                      'provision', 'start', 'stop', 'deprovision',
                      'migrate_prepare', 'migrate_sync', 'migrate_final', 'migrate_finalize',
                      'migrate_rollback', 'migrate_revoke', 'migrate_remove_source',
                      'backup', 'backup_check', 'restore',
                      'upgrade', 'manifest', 'discover',
                      'snapshot_ls', 'snapshot_find', 'file_restore'));
DROP TABLE IF EXISTS cloud_tenant_domains;
ALTER TABLE cloud_servers DROP COLUMN IF EXISTS private_address;
ALTER TABLE cloud_servers DROP COLUMN IF EXISTS cluster_id;
DROP TABLE IF EXISTS cloud_clusters;

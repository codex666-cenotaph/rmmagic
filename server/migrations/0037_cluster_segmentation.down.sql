DELETE FROM cloud_tasks WHERE action = 'firewall_sync';
ALTER TABLE cloud_tasks DROP CONSTRAINT IF EXISTS cloud_tasks_action_check;
ALTER TABLE cloud_tasks ADD CONSTRAINT cloud_tasks_action_check
    CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                      'provision', 'start', 'stop', 'deprovision',
                      'migrate_prepare', 'migrate_sync', 'migrate_final', 'migrate_finalize',
                      'migrate_rollback', 'migrate_revoke', 'migrate_remove_source',
                      'backup', 'backup_check', 'restore',
                      'upgrade', 'manifest', 'discover',
                      'snapshot_ls', 'snapshot_find', 'file_restore',
                      'proxy_sync', 'reconfigure', 'proxy_remove'));
ALTER TABLE cloud_servers
    DROP COLUMN firewall_applied_hash,
    DROP COLUMN firewall_applied_at,
    DROP COLUMN firewall_sync_hash,
    DROP COLUMN firewall_sync_at,
    DROP COLUMN firewall_error;
ALTER TABLE cloud_clusters
    DROP COLUMN vrrp_secret_sealed,
    DROP COLUMN host_firewall,
    DROP COLUMN firewall_allow;

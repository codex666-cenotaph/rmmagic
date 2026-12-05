DELETE FROM cloud_tasks WHERE action = 'proxy_remove';
ALTER TABLE cloud_tasks DROP CONSTRAINT IF EXISTS cloud_tasks_action_check;
ALTER TABLE cloud_tasks ADD CONSTRAINT cloud_tasks_action_check
    CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                      'provision', 'start', 'stop', 'deprovision',
                      'migrate_prepare', 'migrate_sync', 'migrate_final', 'migrate_finalize',
                      'migrate_rollback', 'migrate_revoke', 'migrate_remove_source',
                      'backup', 'backup_check', 'restore',
                      'upgrade', 'manifest', 'discover',
                      'snapshot_ls', 'snapshot_find', 'file_restore',
                      'proxy_sync', 'reconfigure'));
DROP TABLE IF EXISTS cloud_proxy_retirements;

DROP INDEX IF EXISTS cloud_clusters_vrrp_idx;
ALTER TABLE cloud_clusters
    DROP COLUMN IF EXISTS cert_storage_sealed,
    DROP COLUMN IF EXISTS cert_storage,
    DROP COLUMN IF EXISTS vrrp_id,
    DROP COLUMN IF EXISTS proxy_vip,
    ADD COLUMN proxy_server_id uuid REFERENCES cloud_servers(id) ON DELETE SET NULL,
    ADD COLUMN applied_hash text,
    ADD COLUMN applied_at timestamptz,
    ADD COLUMN sync_hash text,
    ADD COLUMN sync_at timestamptz,
    ADD COLUMN proxy_error text,
    ADD COLUMN caddy_version text;
-- Only the primary proxy survives the way back.
UPDATE cloud_clusters cl SET proxy_server_id = p.server_id, applied_hash = p.applied_hash,
       applied_at = p.applied_at, sync_hash = p.sync_hash, sync_at = p.sync_at,
       proxy_error = p.proxy_error, caddy_version = p.caddy_version
FROM cloud_cluster_proxies p WHERE p.cluster_id = cl.id AND p.position = 0;
CREATE UNIQUE INDEX cloud_clusters_proxy_idx ON cloud_clusters (proxy_server_id);
DROP TABLE IF EXISTS cloud_cluster_proxies;

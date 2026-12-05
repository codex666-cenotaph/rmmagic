-- CloudManager: several proxy servers per cluster behind one floating IP.
--
-- A cluster used to have a single proxy server, so the firewall's port
-- forward pointed at that server and broke when the role moved. Now a
-- cluster has an ordered list of proxy servers (position 0 = primary,
-- the rest standby). All of them run Caddy with the same config; with a
-- proxy_vip, keepalived (VRRP) gives that address to the highest-priority
-- healthy proxy, so the port forward targets the VIP and survives a
-- failover or a move of the role.
--
-- Certificates and ACME challenges are shared through S3 storage
-- (cert_storage + cert_storage_sealed), so a standby serves the existing
-- certificates the moment it takes over. These are the cluster's own
-- credentials: proxy servers face the internet and never get backup keys.

CREATE TABLE cloud_cluster_proxies (
    tenant_id     uuid        NOT NULL REFERENCES tenants(id),
    cluster_id    uuid        NOT NULL REFERENCES cloud_clusters(id) ON DELETE CASCADE,
    server_id     uuid        NOT NULL REFERENCES cloud_servers(id) ON DELETE CASCADE,
    -- 0 = primary; standbys follow in order (VRRP priority descends)
    position      smallint    NOT NULL CHECK (position >= 0),
    -- per proxy: hash of the config it runs, of the last one sent
    applied_hash  text,
    applied_at    timestamptz,
    sync_hash     text,
    sync_at       timestamptz,
    proxy_error   text,
    caddy_version text,
    -- keepalived's state as last reported: MASTER (holds the VIP),
    -- BACKUP, FAULT (its proxy check fails) or STOPPED
    vrrp_state    text,
    vrrp_state_at timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (cluster_id, server_id)
);
-- A server runs one Caddy on ports 80/443: it proxies one cluster at most.
CREATE UNIQUE INDEX cloud_cluster_proxies_server_idx ON cloud_cluster_proxies (server_id);
ALTER TABLE cloud_cluster_proxies ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_cluster_proxies USING (tenant_id = current_tenant_id());

INSERT INTO cloud_cluster_proxies (tenant_id, cluster_id, server_id, position, applied_hash, applied_at,
                                   sync_hash, sync_at, proxy_error, caddy_version)
SELECT tenant_id, id, proxy_server_id, 0, applied_hash, applied_at, sync_hash, sync_at, proxy_error, caddy_version
FROM cloud_clusters WHERE proxy_server_id IS NOT NULL;

ALTER TABLE cloud_clusters
    DROP COLUMN proxy_server_id,
    DROP COLUMN applied_hash,
    DROP COLUMN applied_at,
    DROP COLUMN sync_hash,
    DROP COLUMN sync_at,
    DROP COLUMN proxy_error,
    DROP COLUMN caddy_version,
    -- floating IP the port forward points at ('' = none: forward to the
    -- primary proxy's own address)
    ADD COLUMN proxy_vip text NOT NULL DEFAULT '',
    -- VRRP virtual router id (1-255), set while the cluster has a VIP
    ADD COLUMN vrrp_id smallint CHECK (vrrp_id BETWEEN 1 AND 255),
    -- shared certificate storage: {endpoint, bucket, prefix, region}
    ADD COLUMN cert_storage jsonb NOT NULL DEFAULT '{}'::jsonb,
    -- its access key and secret, sealed with the master key
    ADD COLUMN cert_storage_sealed bytea;
-- VRRP ids must differ between clusters that may share a network segment.
CREATE UNIQUE INDEX cloud_clusters_vrrp_idx ON cloud_clusters (tenant_id, vrrp_id) WHERE vrrp_id IS NOT NULL;

-- Servers that lost the proxy role: their Caddy and keepalived are
-- removed by a proxy_remove task once they are online (a standby left
-- running with the VIP's config would fight the new proxies for it).
CREATE TABLE cloud_proxy_retirements (
    server_id  uuid        PRIMARY KEY REFERENCES cloud_servers(id) ON DELETE CASCADE,
    tenant_id  uuid        NOT NULL REFERENCES tenants(id),
    sent_at    timestamptz,
    last_error text,
    created_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE cloud_proxy_retirements ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_proxy_retirements USING (tenant_id = current_tenant_id());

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

GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_cluster_proxies   TO rmm_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_proxy_retirements TO rmm_app;

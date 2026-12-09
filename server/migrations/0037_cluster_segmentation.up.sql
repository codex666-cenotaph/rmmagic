-- CloudManager: network segmentation of clusters.
--
-- VRRP: the proxies' keepalived authenticates its adverts with a random
-- per-cluster secret (sealed with the master key) instead of one derived
-- from the cluster id, and talks unicast to its peers where their
-- addresses are IPs.
--
-- Host firewall: with host_firewall on, every server of the cluster gets
-- an nftables table (inet rmmagic) that lets only the cluster's proxies,
-- its VIP and firewall_allow reach tenant ports, and VRRP only from peer
-- proxies. Desired state, like the proxy config: the worker sends a
-- 'firewall_sync' task when a server's ruleset hash differs from the one
-- it last applied.
ALTER TABLE cloud_clusters
    ADD COLUMN vrrp_secret_sealed bytea,
    ADD COLUMN host_firewall      boolean NOT NULL DEFAULT false,
    -- extra sources (IPs or CIDRs) allowed to tenant ports, e.g. an
    -- admin network that still uses http://<server>:<port>
    ADD COLUMN firewall_allow     text[]  NOT NULL DEFAULT '{}';

ALTER TABLE cloud_servers
    ADD COLUMN firewall_applied_hash text,
    ADD COLUMN firewall_applied_at   timestamptz,
    ADD COLUMN firewall_sync_hash    text,
    ADD COLUMN firewall_sync_at      timestamptz,
    ADD COLUMN firewall_error        text;

ALTER TABLE cloud_tasks DROP CONSTRAINT IF EXISTS cloud_tasks_action_check;
ALTER TABLE cloud_tasks ADD CONSTRAINT cloud_tasks_action_check
    CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                      'provision', 'start', 'stop', 'deprovision',
                      'migrate_prepare', 'migrate_sync', 'migrate_final', 'migrate_finalize',
                      'migrate_rollback', 'migrate_revoke', 'migrate_remove_source',
                      'backup', 'backup_check', 'restore',
                      'upgrade', 'manifest', 'discover',
                      'snapshot_ls', 'snapshot_find', 'file_restore',
                      'proxy_sync', 'reconfigure', 'proxy_remove', 'firewall_sync'));

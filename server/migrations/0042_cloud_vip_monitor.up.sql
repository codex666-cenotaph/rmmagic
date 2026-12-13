-- CloudManager: floating IP (VRRP) monitor. Proxies report whether the
-- cluster's VIP is actually on one of their interfaces (not only what
-- keepalived believes); the worker raises an alert and restarts
-- keepalived on the proxies when none holds it.
ALTER TABLE cloud_cluster_proxies
    ADD COLUMN vip_held       boolean,
    ADD COLUMN vip_checked_at timestamptz;
ALTER TABLE cloud_clusters
    -- since when no proxy has reported holding the VIP (NULL: one does)
    ADD COLUMN vip_lost_since     timestamptz,
    -- the last automatic keepalived restart, and how many this outage
    ADD COLUMN vip_remediated_at  timestamptz,
    ADD COLUMN vip_remediations   int NOT NULL DEFAULT 0;

-- The monitor's alerts (rule cloud_vip, opened on the primary proxy).
ALTER TABLE alerts DROP CONSTRAINT alerts_rule_type_check;
ALTER TABLE alerts ADD CONSTRAINT alerts_rule_type_check
    CHECK (rule_type IN ('cpu_pct','mem_pct','disk_pct','offline','service_down','docker','kubernetes','hardware','cloud_vip'));

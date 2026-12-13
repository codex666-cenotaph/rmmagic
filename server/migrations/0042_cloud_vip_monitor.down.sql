DELETE FROM alerts WHERE rule_type = 'cloud_vip';
ALTER TABLE alerts DROP CONSTRAINT alerts_rule_type_check;
ALTER TABLE alerts ADD CONSTRAINT alerts_rule_type_check
    CHECK (rule_type IN ('cpu_pct','mem_pct','disk_pct','offline','service_down','docker','kubernetes','hardware'));
ALTER TABLE cloud_clusters DROP COLUMN IF EXISTS vip_lost_since,
    DROP COLUMN IF EXISTS vip_remediated_at, DROP COLUMN IF EXISTS vip_remediations;
ALTER TABLE cloud_cluster_proxies DROP COLUMN IF EXISTS vip_held, DROP COLUMN IF EXISTS vip_checked_at;

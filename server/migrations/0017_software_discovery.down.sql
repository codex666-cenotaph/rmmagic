-- Alerts from the discovery rule types can't satisfy the old constraint;
-- they are history of a feature being removed, so drop them.
DELETE FROM alerts WHERE rule_type IN ('docker', 'kubernetes');
ALTER TABLE alerts DROP CONSTRAINT alerts_rule_type_check;
ALTER TABLE alerts ADD CONSTRAINT alerts_rule_type_check
    CHECK (rule_type IN ('cpu_pct','mem_pct','disk_pct','offline','service_down'));

DROP TABLE IF EXISTS device_monitors;
DROP TABLE IF EXISTS device_software;
DROP TABLE IF EXISTS device_discovery;

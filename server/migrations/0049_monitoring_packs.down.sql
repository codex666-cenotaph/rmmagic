-- Back to monitoring policies. Policies come back as they were at the
-- upgrade (policies_legacy); assignments created or changed since are
-- lost. Alerts of the built-in packs get their legacy rule type and key
-- back (the inverse of the up migration); alerts of imported packs, and
-- severity_changed deliveries, have no legacy form and are deleted.

ALTER TABLE policies_legacy RENAME TO policies;
GRANT SELECT, INSERT, UPDATE, DELETE ON policies TO rmm_app;

DELETE FROM notification_deliveries WHERE event = 'severity_changed';
ALTER TABLE notification_deliveries DROP CONSTRAINT notification_deliveries_event_check;
ALTER TABLE notification_deliveries ADD CONSTRAINT notification_deliveries_event_check
    CHECK (event IN ('fired', 'resolved'));

ALTER TABLE alerts DROP CONSTRAINT alerts_pack_rule_check;
ALTER TABLE alerts DROP CONSTRAINT alerts_rule_type_check;
ALTER TABLE alerts ADD COLUMN policy_id uuid REFERENCES policies(id) ON DELETE SET NULL;

-- Alerts no legacy rule type describes (imported packs).
DELETE FROM alerts a
WHERE a.rule_type = 'pack'
  AND NOT EXISTS (SELECT 1 FROM (VALUES ('offline',      'core.agent',      'offline'),
                 ('service_down', 'core.os',         'service_down'),
                 ('cpu_pct',      'core.cpu',        'usage'),
                 ('mem_pct',      'core.memory',     'usage'),
                 ('disk_pct',     'core.disk',       'usage'),
                 ('hardware',     'core.hardware',   'health'),
                 ('docker',       'core.docker',     'health'),
                 ('kubernetes',   'core.kubernetes', 'health')) AS m(rule_type, pack_id, rule_id)
                  WHERE m.pack_id = a.pack_id AND m.rule_id = a.rule_id);

-- '<device>:<pack>/<rule>[:<cond>]' -> '<device>:<rule_type>[:<cond>]'.
-- Keys not of that form (the "closed on upgrade" rows) are kept as they are.
UPDATE alerts a SET
    rule_type = m.rule_type,
    dedup_key = CASE
        WHEN starts_with(a.dedup_key, a.device_id::text || ':' || m.pack_id || '/' || m.rule_id)
            THEN a.device_id::text || ':' || m.rule_type
                 || substr(a.dedup_key, length(a.device_id::text) + length(m.pack_id) + length(m.rule_id) + 3)
        ELSE a.dedup_key END,
    policy_id = (SELECT p.id FROM policies p
                 WHERE md5(p.id::text || ':' || m.pack_id)::uuid = a.assignment_id)
FROM (VALUES ('offline',      'core.agent',      'offline'),
             ('service_down', 'core.os',         'service_down'),
             ('cpu_pct',      'core.cpu',        'usage'),
             ('mem_pct',      'core.memory',     'usage'),
             ('disk_pct',     'core.disk',       'usage'),
             ('hardware',     'core.hardware',   'health'),
             ('docker',       'core.docker',     'health'),
             ('kubernetes',   'core.kubernetes', 'health')) AS m(rule_type, pack_id, rule_id)
WHERE a.rule_type = 'pack' AND m.pack_id = a.pack_id AND m.rule_id = a.rule_id;

ALTER TABLE alerts ADD CONSTRAINT alerts_rule_type_check
    CHECK (rule_type IN ('cpu_pct','mem_pct','disk_pct','offline','service_down','docker','kubernetes','hardware','cloud_vip'));
DROP INDEX alerts_pack_firing_idx;
ALTER TABLE alerts
    DROP COLUMN pack_id,
    DROP COLUMN rule_id,
    DROP COLUMN instance,
    DROP COLUMN assignment_id;

DROP TABLE device_rule_states;
DROP TABLE device_pack_health;
DROP TABLE pack_assignments;
DROP TABLE monitoring_packs;

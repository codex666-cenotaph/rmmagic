-- Monitoring packs replace the monitoring policies (docs/PACKS.md).
--
-- Built-in packs (core.*) live in the server binary; imported packs are
-- rows of monitoring_packs. Assignments enable a pack for a scope with
-- per-rule overrides and channels (the successor of a policy). The worker
-- stores each device's health tree and per-rule states.
--
-- Every existing policy converts to assignments with the same scope,
-- channels and thresholds, and every alert of a policy rule type is
-- re-keyed in place, so nobody gets new alerts and open alerts stay open
-- across the upgrade. This SQL is the counterpart of
-- packs.ConvertLegacyRules / ConvertLegacyAlert / LegacyAssignmentID and
-- is tested against them (packs_migration_integration_test.go).

-- Imported packs. Built-in packs are not stored: they are identical for
-- every tenant and change with the server version.
CREATE TABLE monitoring_packs (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       uuid NOT NULL REFERENCES tenants(id),
    pack_id         text NOT NULL CHECK (pack_id ~ '^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)+$'
                                         AND length(pack_id) <= 64 AND pack_id NOT LIKE 'core.%'),
    name            text NOT NULL,
    version         text NOT NULL,
    kind            text NOT NULL CHECK (kind IN ('os', 'hardware', 'app')),
    manifest        jsonb NOT NULL,             -- the manifest as imported (packs.Parse input)
    digest          text NOT NULL,              -- packs.Pack.Digest()
    has_scripts     boolean NOT NULL,
    -- not_required: no scripts. pending/approved/rejected: scripts need a
    -- person's approval of exactly this digest before the pack is used.
    approval        text NOT NULL CHECK (approval IN ('not_required', 'pending', 'approved', 'rejected')),
    approved_digest text,
    approved_by     uuid REFERENCES users(id) ON DELETE SET NULL,
    approved_at     timestamptz,
    imported_by     uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, pack_id),
    CHECK ((approval = 'approved') = (approved_digest IS NOT NULL AND approved_digest = digest)),
    CHECK ((approval = 'not_required') = (NOT has_scripts))
);

-- Successor of policies: one pack per assignment.
CREATE TABLE pack_assignments (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    -- core.* (binary) or monitoring_packs.pack_id; checked by the API.
    -- Deleting an imported pack deletes its assignments in the same tx.
    pack_id     text NOT NULL,
    name        text NOT NULL DEFAULT '',
    scope_type  text NOT NULL CHECK (scope_type IN ('tenant', 'customer', 'site', 'device', 'tag')),
    scope_id    uuid,
    scope_tag   text,
    enabled     boolean NOT NULL DEFAULT true,
    overrides   jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(overrides) = 'object'),  -- {rule_id: packs.Override}
    channel_ids uuid[] NOT NULL DEFAULT '{}',
    created_by  uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT pack_assignments_scope_target_check CHECK (
        (scope_type = 'tenant' AND scope_id IS NULL AND scope_tag IS NULL)
        OR (scope_type IN ('customer', 'site', 'device') AND scope_id IS NOT NULL AND scope_tag IS NULL)
        OR (scope_type = 'tag' AND scope_id IS NULL AND scope_tag IS NOT NULL AND length(trim(scope_tag)) > 0))
);
CREATE INDEX pack_assignments_tenant_idx ON pack_assignments (tenant_id, pack_id);

-- Latest health tree per device (packs.Node), written every pass.
CREATE TABLE device_pack_health (
    device_id    uuid PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    tenant_id    uuid NOT NULL REFERENCES tenants(id),
    state        text CHECK (state IN ('healthy', 'warning', 'critical', 'unknown')),  -- NULL: no packs apply
    tree         jsonb NOT NULL,
    -- Detection outcome per effective pack: {pack_id: positive|negative|unknown}.
    detections   jsonb NOT NULL DEFAULT '{}',
    evaluated_at timestamptz NOT NULL
);
CREATE INDEX device_pack_health_tenant_idx ON device_pack_health (tenant_id, state);

-- One row per packs.RuleResult (instance '' = the rule summary), for fleet
-- queries ("every device whose Docker is critical") and state_since.
CREATE TABLE device_rule_states (
    tenant_id     uuid NOT NULL REFERENCES tenants(id),
    device_id     uuid NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    pack_id       text NOT NULL,
    rule_id       text NOT NULL,
    instance      text NOT NULL DEFAULT '',
    state         text NOT NULL CHECK (state IN ('healthy', 'warning', 'critical', 'unknown')),
    message       text NOT NULL DEFAULT '',
    value         jsonb,                    -- number or string; NULL when none
    evaluated     boolean NOT NULL,
    assignment_id uuid REFERENCES pack_assignments(id) ON DELETE SET NULL,
    state_since   timestamptz NOT NULL DEFAULT now(),   -- last state change
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, pack_id, rule_id, instance)
);
CREATE INDEX device_rule_states_tenant_idx ON device_rule_states (tenant_id, pack_id, rule_id, state);

-- Alerts: pack attribution replaces policy attribution.
ALTER TABLE alerts
    ADD COLUMN pack_id       text,
    ADD COLUMN rule_id       text,
    ADD COLUMN instance      text NOT NULL DEFAULT '',
    ADD COLUMN assignment_id uuid REFERENCES pack_assignments(id) ON DELETE SET NULL;
ALTER TABLE alerts DROP CONSTRAINT alerts_rule_type_check;

-- A threshold rule can move between warning and critical while its alert
-- is open: the alert is updated in place and its channels are told.
ALTER TABLE notification_deliveries DROP CONSTRAINT notification_deliveries_event_check;
ALTER TABLE notification_deliveries ADD CONSTRAINT notification_deliveries_event_check
    CHECK (event IN ('fired', 'resolved', 'severity_changed'));

-- ---------------------------------------------------------------------
-- Data migration 1: policies -> assignments. One assignment per (policy,
-- rule type present as a JSON object), same tenant, name, scope, enabled
-- flag, channels, creator and timestamps (the oldest-first tie-break is
-- unchanged). A legacy rule has one threshold at its severity; the other
-- level stays off, so nothing new fires.
-- ---------------------------------------------------------------------

CREATE FUNCTION pg_temp.arr(j jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS
  $$ SELECT CASE WHEN jsonb_typeof(j) = 'array' THEN j ELSE '[]'::jsonb END $$;
CREATE FUNCTION pg_temp.sev(j jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS   -- '' -> warning
  $$ SELECT to_jsonb(CASE WHEN j->>'severity' = 'critical' THEN 'critical' ELSE 'warning' END) $$;
-- Absent or JSON null -> the Go zero value (what json.Unmarshal gives).
-- A value of the wrong type is kept: the override then fails validation
-- and the rule is held (unknown, never fires), as the worker skipped such
-- a policy.
CREATE FUNCTION pg_temp.nz(v jsonb, dflt jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS
  $$ SELECT CASE WHEN v IS NULL OR jsonb_typeof(v) = 'null' THEN dflt ELSE v END $$;
-- A single legacy threshold at its severity; the other level stays off.
CREATE FUNCTION pg_temp.lvl(j jsonb, v jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS
  $$ SELECT jsonb_build_object(CASE WHEN j->>'severity' = 'critical' THEN 'critical' ELSE 'warning' END,
                               pg_temp.nz(v, '0')) $$;

INSERT INTO pack_assignments (id, tenant_id, pack_id, name, scope_type, scope_id, scope_tag,
                              enabled, overrides, channel_ids, created_by, created_at, updated_at)
SELECT md5(p.id::text || ':' || c.pack_id)::uuid, p.tenant_id, c.pack_id, p.name,
       p.scope_type, p.scope_id, p.scope_tag, p.enabled,
       jsonb_build_object(c.rule_id, c.override), p.channel_ids, p.created_by, p.created_at, p.updated_at
FROM policies p
CROSS JOIN LATERAL (VALUES
  ('offline', 'core.agent', 'offline', jsonb_build_object('enabled', true,
      'thresholds', pg_temp.lvl(p.rules->'offline', p.rules->'offline'->'after_s'))),
  ('service_down', 'core.os', 'service_down', jsonb_build_object('enabled', true,
      'params', jsonb_build_object('services', pg_temp.arr(p.rules->'service_down'->'services'),
                                   'severity', pg_temp.sev(p.rules->'service_down')))),
  ('cpu_pct', 'core.cpu', 'usage', jsonb_build_object('enabled', true,
      'thresholds', pg_temp.lvl(p.rules->'cpu_pct', p.rules->'cpu_pct'->'threshold'))),
  ('mem_pct', 'core.memory', 'usage', jsonb_build_object('enabled', true,
      'thresholds', pg_temp.lvl(p.rules->'mem_pct', p.rules->'mem_pct'->'threshold'))),
  ('disk_pct', 'core.disk', 'usage', jsonb_build_object('enabled', true,
      'thresholds', pg_temp.lvl(p.rules->'disk_pct', p.rules->'disk_pct'->'threshold'),
      'params', jsonb_build_object('instances', pg_temp.arr(p.rules->'disk_pct'->'mounts')))),
  ('hardware', 'core.hardware', 'health', jsonb_build_object('enabled', true,
      'params', jsonb_build_object(
          'min_health',    pg_temp.nz(p.rules->'hardware'->'min_health', '""'),
          'kinds',         pg_temp.arr(p.rules->'hardware'->'kinds'),
          'ignore',        pg_temp.arr(p.rules->'hardware'->'ignore'),
          'iml',           pg_temp.nz(p.rules->'hardware'->'iml', 'false'),
          'stale_after_s', pg_temp.nz(p.rules->'hardware'->'stale_after_s', '0'),
          'severity',      pg_temp.nz(p.rules->'hardware'->'severity', '""')))),   -- "" = follow health
  ('docker', 'core.docker', 'health', jsonb_build_object('enabled', true,
      'params', jsonb_build_object(
          'containers', pg_temp.arr(p.rules->'docker'->'containers'),
          'ignore',     pg_temp.arr(p.rules->'docker'->'ignore'),
          'severity',   pg_temp.sev(p.rules->'docker')))),
  ('kubernetes', 'core.kubernetes', 'health', jsonb_build_object('enabled', true,
      'params', jsonb_build_object(
          'namespaces',        pg_temp.arr(p.rules->'kubernetes'->'namespaces'),
          'ignore_namespaces', pg_temp.arr(p.rules->'kubernetes'->'ignore_namespaces'),
          'restart_threshold', pg_temp.nz(p.rules->'kubernetes'->'restart_threshold', '0'),
          'severity',          pg_temp.sev(p.rules->'kubernetes'))))
) AS c(rule_type, pack_id, rule_id, override)
WHERE jsonb_typeof(p.rules) = 'object' AND jsonb_typeof(p.rules->c.rule_type) = 'object';

-- ---------------------------------------------------------------------
-- Data migration 2: alerts (firing and resolved) of policy rule types ->
-- pack rules, re-keyed in place (never closed and re-fired): the next
-- worker pass finds the same dedup key open.
-- '<device>:<rule_type>[:<cond>]' -> '<device>:<pack>/<rule>[:<cond>]'.
-- The new keys contain '/', which no old key does, and the mapping is
-- injective, so alerts_dedup_firing cannot collide during the update.
-- ---------------------------------------------------------------------

UPDATE alerts a SET
    rule_type = 'pack',
    pack_id   = m.pack_id,
    rule_id   = m.rule_id,
    dedup_key = a.device_id::text || ':' || m.pack_id || '/' || m.rule_id
                || substr(a.dedup_key, length(a.device_id::text) + length(a.rule_type) + 2),
    instance  = CASE
        WHEN m.instance_prefix IS NULL THEN ''
        WHEN starts_with(substr(a.dedup_key, length(a.device_id::text) + length(a.rule_type) + 3), m.instance_prefix)
            THEN substr(a.dedup_key, length(a.device_id::text) + length(a.rule_type) + 3 + length(m.instance_prefix))
        ELSE '' END,
    assignment_id = (SELECT pa.id FROM pack_assignments pa
                     WHERE pa.id = md5(a.policy_id::text || ':' || m.pack_id)::uuid)
FROM (VALUES
    ('offline',      'core.agent',      'offline',      NULL),
    ('service_down', 'core.os',         'service_down', ''),
    ('cpu_pct',      'core.cpu',        'usage',        NULL),
    ('mem_pct',      'core.memory',     'usage',        NULL),
    ('disk_pct',     'core.disk',       'usage',        ''),
    ('hardware',     'core.hardware',   'health',       'component:'),
    ('docker',       'core.docker',     'health',       'container:'),
    ('kubernetes',   'core.kubernetes', 'health',       'node:')
) AS m(rule_type, pack_id, rule_id, instance_prefix)
WHERE a.rule_type = m.rule_type
  AND (a.dedup_key = a.device_id::text || ':' || a.rule_type
       OR (starts_with(a.dedup_key, a.device_id::text || ':' || a.rule_type || ':')
           AND length(a.dedup_key) > length(a.device_id::text) + length(a.rule_type) + 2));

-- Rows of a legacy type whose key does not have that form (none expected):
-- map the rule, keep the key, and close them if firing (nothing can match them).
UPDATE alerts a SET rule_type = 'pack', pack_id = m.pack_id, rule_id = m.rule_id,
       status = 'resolved', resolved_at = coalesce(a.resolved_at, now())
FROM (VALUES ('offline','core.agent','offline'), ('service_down','core.os','service_down'),
             ('cpu_pct','core.cpu','usage'), ('mem_pct','core.memory','usage'),
             ('disk_pct','core.disk','usage'), ('hardware','core.hardware','health'),
             ('docker','core.docker','health'), ('kubernetes','core.kubernetes','health'))
     AS m(rule_type, pack_id, rule_id)
WHERE a.rule_type = m.rule_type;

ALTER TABLE alerts ADD CONSTRAINT alerts_rule_type_check CHECK (rule_type IN ('pack', 'cloud_vip'));
ALTER TABLE alerts ADD CONSTRAINT alerts_pack_rule_check
    CHECK ((rule_type = 'pack') = (pack_id IS NOT NULL AND rule_id IS NOT NULL));
ALTER TABLE alerts DROP COLUMN policy_id;
CREATE INDEX alerts_pack_firing_idx ON alerts (tenant_id, pack_id, rule_id) WHERE status = 'firing';

-- policies is kept read-only for one release (rollback reference), then dropped.
ALTER TABLE policies RENAME TO policies_legacy;
REVOKE INSERT, UPDATE, DELETE ON policies_legacy FROM rmm_app;

GRANT SELECT, INSERT, UPDATE, DELETE ON monitoring_packs, pack_assignments,
                                         device_pack_health, device_rule_states TO rmm_app;
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['monitoring_packs', 'pack_assignments', 'device_pack_health', 'device_rule_states'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format(
            'CREATE POLICY tenant_isolation ON %I TO rmm_app
             USING (tenant_id = (SELECT current_tenant_id()))
             WITH CHECK (tenant_id = (SELECT current_tenant_id()))', t);
    END LOOP;
END
$$;

DROP FUNCTION pg_temp.arr(jsonb);
DROP FUNCTION pg_temp.sev(jsonb);
DROP FUNCTION pg_temp.lvl(jsonb, jsonb);
DROP FUNCTION pg_temp.nz(jsonb, jsonb);

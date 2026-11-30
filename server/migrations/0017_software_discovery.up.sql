-- Software discovery + monitoring of discovered software.
--
-- Agents detect well-known software (Docker, Kubernetes, ...) with
-- pluggable detection rules at start and every few hours, and upload a
-- full report. For software seen active, the agent runs a matching
-- monitor every minute and uploads its snapshot.
--
-- device_discovery: one row per device — when the last pass ran and
--   which rules it evaluated (so "not installed" is distinguishable
--   from "agent doesn't know that rule").
-- device_software:  one row per installed piece of software per device;
--   rows for evaluated-but-absent rules are deleted on each report.
-- device_monitors:  latest monitor snapshot per (device, monitor).
--   status 'error' means the software is unhealthy (daemon down,
--   kubelet failing); policies alert on it.

CREATE TABLE device_discovery (
    device_id  uuid PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    tenant_id  uuid NOT NULL REFERENCES tenants(id),
    ran_at     timestamptz NOT NULL,
    rules      text[] NOT NULL DEFAULT '{}',
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX device_discovery_tenant_idx ON device_discovery (tenant_id);

CREATE TABLE device_software (
    tenant_id     uuid NOT NULL REFERENCES tenants(id),
    device_id     uuid NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    name          text NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    display_name  text NOT NULL DEFAULT '',
    category      text NOT NULL DEFAULT '',
    active        boolean NOT NULL DEFAULT false,
    version       text NOT NULL DEFAULT '',
    variants      text[] NOT NULL DEFAULT '{}',
    evidence      text[] NOT NULL DEFAULT '{}',
    monitor       text NOT NULL DEFAULT '',
    first_seen_at timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, name)
);
CREATE INDEX device_software_tenant_name_idx ON device_software (tenant_id, name);

CREATE TABLE device_monitors (
    tenant_id    uuid NOT NULL REFERENCES tenants(id),
    device_id    uuid NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    name         text NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    status       text NOT NULL CHECK (status IN ('ok', 'error')),
    error        text NOT NULL DEFAULT '',
    data         jsonb NOT NULL DEFAULT 'null',
    collected_at timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, name)
);
CREATE INDEX device_monitors_tenant_idx ON device_monitors (tenant_id);

-- Alert rules for discovered software.
ALTER TABLE alerts DROP CONSTRAINT alerts_rule_type_check;
ALTER TABLE alerts ADD CONSTRAINT alerts_rule_type_check
    CHECK (rule_type IN ('cpu_pct','mem_pct','disk_pct','offline','service_down','docker','kubernetes'));

GRANT SELECT, INSERT, UPDATE, DELETE ON device_discovery, device_software, device_monitors TO rmm_app;

DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['device_discovery', 'device_software', 'device_monitors'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format(
            'CREATE POLICY tenant_isolation ON %I TO rmm_app
             USING (tenant_id = current_tenant_id())
             WITH CHECK (tenant_id = current_tenant_id())', t);
    END LOOP;
END
$$;

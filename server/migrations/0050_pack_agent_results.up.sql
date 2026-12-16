-- Monitoring packs, agent phase (docs/PACKS.md, "Agent phase"): what the
-- server delivered to each device's agent, and what the agent reported
-- back (detection probe results and script monitor results).

-- The last signed bundle a device fetched: which packs (at which digest)
-- with which agent-side probes and script monitors. Results are accepted
-- only for what is in it.
CREATE TABLE device_pack_bundles (
    device_id   uuid PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    -- {pack_id: {digest, probes: [index], monitors: [monitor_id]}}
    packs       jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(packs) = 'object'),
    content_sha256 text NOT NULL,
    issued_at   timestamptz NOT NULL,
    fetched_at  timestamptz NOT NULL
);

-- Latest result of each agent-side detection probe (file, registry,
-- process, script) per device.
CREATE TABLE device_pack_detections (
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    device_id   uuid NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    pack_id     text NOT NULL,
    digest      text NOT NULL,
    probe_index int  NOT NULL CHECK (probe_index BETWEEN 0 AND 19),
    state       text NOT NULL CHECK (state IN ('positive', 'negative', 'unknown')),
    reason      text NOT NULL DEFAULT '',
    reported_at timestamptz NOT NULL,
    PRIMARY KEY (device_id, pack_id, probe_index)
);
CREATE INDEX device_pack_detections_tenant_idx ON device_pack_detections (tenant_id);

-- Latest run of each script monitor per device. output is the parsed
-- packs.MonitorOutput (NULL when the run failed; error says why); stdout
-- and stderr are kept (capped) for the dashboard's "show output".
CREATE TABLE device_pack_results (
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    device_id   uuid NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    pack_id     text NOT NULL,
    digest      text NOT NULL,
    monitor_id  text NOT NULL,
    started_at  timestamptz NOT NULL,
    finished_at timestamptz NOT NULL,
    -- Server receipt time, corrected for how long the agent held the
    -- result; freshness (3 x interval) is judged on it.
    collected_at timestamptz NOT NULL,
    exit_code   int,
    timed_out   boolean NOT NULL DEFAULT false,
    error       text NOT NULL DEFAULT '',
    output      jsonb,
    stdout      text NOT NULL DEFAULT '',
    stderr      text NOT NULL DEFAULT '',
    truncated   boolean NOT NULL DEFAULT false,
    PRIMARY KEY (device_id, pack_id, monitor_id)
);
CREATE INDEX device_pack_results_tenant_idx ON device_pack_results (tenant_id);

GRANT SELECT, INSERT, UPDATE, DELETE ON device_pack_bundles, device_pack_detections,
                                         device_pack_results TO rmm_app;
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['device_pack_bundles', 'device_pack_detections', 'device_pack_results'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format(
            'CREATE POLICY tenant_isolation ON %I TO rmm_app
             USING (tenant_id = (SELECT current_tenant_id()))
             WITH CHECK (tenant_id = (SELECT current_tenant_id()))', t);
    END LOOP;
END
$$;

-- Maintenance settings (Settings → Maintenance).
--
-- agent_release_settings is GLOBAL, like the agent_releases catalog it
-- trims: one row, how many agent versions each channel keeps. No row means
-- the default (10). 0 keeps every version. The worker deletes older
-- releases, never the newest build of a platform and never a version a
-- device still runs or is being updated to.
CREATE TABLE agent_release_settings (
    id            boolean     PRIMARY KEY DEFAULT true CHECK (id),
    keep_versions int         NOT NULL DEFAULT 10
                  CHECK (keep_versions = 0 OR keep_versions BETWEEN 1 AND 1000),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE ON agent_release_settings TO rmm_app;
GRANT DELETE ON agent_releases TO rmm_app;

-- Versions still needed by some tenant's devices, across tenants (the
-- worker trims the global catalog without a tenant context).
CREATE FUNCTION agent_versions_in_use()
RETURNS SETOF text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT agent_version FROM devices WHERE status = 'active' AND agent_version <> ''
    UNION
    SELECT version FROM device_updates WHERE phase IN ('offered', 'downloading', 'verified')
    UNION
    SELECT current_version FROM agent_rollouts
    WHERE status IN ('running', 'paused') AND current_version <> ''
$$;
REVOKE ALL ON FUNCTION agent_versions_in_use() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION agent_versions_in_use() TO rmm_app;

-- Per tenant: devices offline this many days are decommissioned (their
-- credentials revoked, as with the Decommission button). No row means the
-- default (90). 0 turns it off.
CREATE TABLE device_maintenance_settings (
    tenant_id                 uuid        PRIMARY KEY REFERENCES tenants(id),
    decommission_offline_days int         NOT NULL DEFAULT 90
                              CHECK (decommission_offline_days = 0
                                     OR decommission_offline_days BETWEEN 7 AND 3650),
    updated_at                timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE device_maintenance_settings ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON device_maintenance_settings USING (tenant_id = current_tenant_id());
GRANT SELECT, INSERT, UPDATE ON device_maintenance_settings TO rmm_app;

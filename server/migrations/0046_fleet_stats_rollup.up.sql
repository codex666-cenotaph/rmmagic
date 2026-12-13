-- Fleet load chart (dashboard): a per-minute summary per site, so the 24h
-- chart reads ~1,440 rows per site instead of every raw sample (about
-- 3.5 s at 5,000 devices). Maintained by the worker (store.RollupFleetStats);
-- the chart reads finished minutes from here and the last few raw.
-- Scope is always by customer or site, so per-site sums serve every user.
CREATE TABLE fleet_stats_minute (
    tenant_id  uuid        NOT NULL REFERENCES tenants(id),
    site_id    uuid        NOT NULL,
    minute     timestamptz NOT NULL,
    cpu_sum    float8      NOT NULL,
    n          int         NOT NULL,   -- samples
    mem_sum    float8      NOT NULL,   -- sum of memory % over samples with a total
    mem_n      int         NOT NULL,
    devices    int         NOT NULL,   -- devices that reported in the minute
    PRIMARY KEY (tenant_id, site_id, minute)
);
CREATE INDEX fleet_stats_minute_tenant_minute_idx ON fleet_stats_minute (tenant_id, minute);
ALTER TABLE fleet_stats_minute ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON fleet_stats_minute USING (tenant_id = current_tenant_id());

-- The span the summary is complete for, per RMM tenant (minutes without
-- samples have no rows, so coverage is recorded here).
CREATE TABLE fleet_stats_rollup_state (
    tenant_id     uuid        PRIMARY KEY REFERENCES tenants(id),
    rolled_from   timestamptz NOT NULL,
    rolled_until  timestamptz NOT NULL
);
ALTER TABLE fleet_stats_rollup_state ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON fleet_stats_rollup_state USING (tenant_id = current_tenant_id());

GRANT SELECT, INSERT, UPDATE, DELETE ON fleet_stats_minute, fleet_stats_rollup_state TO rmm_app;

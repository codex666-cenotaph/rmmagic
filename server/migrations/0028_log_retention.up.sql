-- Log retention: how long finished job history (RMM jobs and CloudManager
-- tasks, with their output) is kept. One row per tenant; no row, or
-- job_log_days = 0, keeps everything (the behaviour before this setting).
-- The worker deletes finished jobs older than the window in batches.
CREATE TABLE log_retention_settings (
    tenant_id    uuid        PRIMARY KEY REFERENCES tenants(id),
    job_log_days int         NOT NULL DEFAULT 0
                 CHECK (job_log_days = 0 OR job_log_days BETWEEN 7 AND 3650),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE log_retention_settings ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON log_retention_settings USING (tenant_id = current_tenant_id());
GRANT SELECT, INSERT, UPDATE ON log_retention_settings TO rmm_app;

-- The pruner removes finished jobs together with their output.
GRANT DELETE ON jobs, job_outputs TO rmm_app;

-- Finds prunable jobs per tenant oldest-first without a full scan.
CREATE INDEX jobs_tenant_finished_idx ON jobs (tenant_id, finished_at)
    WHERE status IN ('succeeded', 'failed', 'timed_out', 'expired');

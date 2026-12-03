DROP INDEX IF EXISTS jobs_tenant_finished_idx;
REVOKE DELETE ON jobs, job_outputs FROM rmm_app;
DROP TABLE IF EXISTS log_retention_settings;

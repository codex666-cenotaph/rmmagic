-- Rolling agent updates: one job per tenant that walks every outdated
-- agent one at a time, offering each the newest release for its update
-- channel, OS and architecture.
--
-- The worker moves to the next device once the current one reconnects on
-- the new version. A failed or rolled-back update (or no confirmation in
-- time) pauses the job; resuming picks up whichever agents are still
-- outdated. Offline agents are not waited for: they are updated when they
-- reconnect while the job runs, and the job completes once no agent is
-- outdated anymore.

CREATE TABLE agent_rollouts (
    id                 uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id          uuid        NOT NULL REFERENCES tenants(id),
    status             text        NOT NULL DEFAULT 'running'
                       CHECK (status IN ('running', 'paused', 'completed', 'cancelled')),
    -- the device being updated now, and the version it was offered
    current_device_id  uuid        REFERENCES devices(id) ON DELETE SET NULL,
    current_version    text        NOT NULL DEFAULT '',
    current_started_at timestamptz,
    -- why the job paused; the device that failed, if one did
    paused_device_id   uuid        REFERENCES devices(id) ON DELETE SET NULL,
    paused_reason      text        NOT NULL DEFAULT '',
    -- devices the operator chose to skip when resuming after a failure
    skipped_device_ids uuid[]      NOT NULL DEFAULT '{}',
    updated_count      integer     NOT NULL DEFAULT 0,
    created_by         uuid,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    finished_at        timestamptz
);
-- One active (running or paused) job per tenant.
CREATE UNIQUE INDEX agent_rollouts_active_idx ON agent_rollouts (tenant_id)
    WHERE status IN ('running', 'paused');
CREATE INDEX agent_rollouts_tenant_idx ON agent_rollouts (tenant_id, created_at DESC);
ALTER TABLE agent_rollouts ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON agent_rollouts USING (tenant_id = current_tenant_id());

GRANT SELECT, INSERT, UPDATE, DELETE ON agent_rollouts TO rmm_app;

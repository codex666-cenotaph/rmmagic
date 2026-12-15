-- One-time run proposals from the AI assistant.
--
-- The assistant may only run scripts a person cleared for AI. When no
-- cleared script fits, it can propose a single run of an uncleared script
-- in the chat: the user sees the exact script version, device and
-- parameters and approves (or rejects) that one run. Approving runs the
-- script once as the user; it does not clear the script for AI.
CREATE TABLE assistant_run_proposals (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       uuid NOT NULL REFERENCES tenants(id),
    user_id         uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    conversation_id uuid REFERENCES assistant_conversations(id) ON DELETE CASCADE,
    script_id       uuid NOT NULL REFERENCES scripts(id),
    -- The version the user is shown and approves; a later edit voids it.
    script_version  int  NOT NULL,
    device_id       uuid NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    parameters      jsonb NOT NULL DEFAULT '{}',
    timeout_s       int  NOT NULL DEFAULT 300,
    reason          text NOT NULL DEFAULT '',
    status          text NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'approved', 'rejected')),
    job_id          uuid REFERENCES jobs(id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    expires_at      timestamptz NOT NULL,
    decided_at      timestamptz
);
CREATE INDEX assistant_run_proposals_user_idx
    ON assistant_run_proposals (tenant_id, user_id, created_at DESC);

GRANT SELECT, INSERT, UPDATE, DELETE ON assistant_run_proposals TO rmm_app;

ALTER TABLE assistant_run_proposals ENABLE ROW LEVEL SECURITY;
ALTER TABLE assistant_run_proposals FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON assistant_run_proposals TO rmm_app
    USING (tenant_id = (SELECT current_tenant_id()))
    WITH CHECK (tenant_id = (SELECT current_tenant_id()));

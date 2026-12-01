-- "Cleared for AI": a person must review and approve a script before the
-- AI assistant (or the MCP server) may run it. Approval is per script
-- version: changing the body, language or parameters revokes it (enforced
-- in UpdateScript), so an approved script can't be edited and then run.
ALTER TABLE scripts
    ADD COLUMN ai_cleared    boolean NOT NULL DEFAULT false,
    ADD COLUMN ai_cleared_by uuid REFERENCES users(id) ON DELETE SET NULL,
    ADD COLUMN ai_cleared_at timestamptz;

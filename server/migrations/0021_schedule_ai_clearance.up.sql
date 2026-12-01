-- Schedules (and health checks) created or last changed by the AI
-- assistant only fire while their script is cleared for AI. Without this,
-- a schedule set up for an approved script would keep running the script
-- after it was edited (which revokes the approval), since schedules run
-- the script's current body.
ALTER TABLE schedules ADD COLUMN requires_ai_clearance boolean NOT NULL DEFAULT false;

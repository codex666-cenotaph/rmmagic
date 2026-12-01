-- Tenant-specific instructions for the AI assistant ("way of working"),
-- appended to the built-in system prompt.
ALTER TABLE assistant_settings ADD COLUMN custom_prompt text NOT NULL DEFAULT '';

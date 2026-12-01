ALTER TABLE scripts
    DROP COLUMN IF EXISTS ai_cleared_at,
    DROP COLUMN IF EXISTS ai_cleared_by,
    DROP COLUMN IF EXISTS ai_cleared;

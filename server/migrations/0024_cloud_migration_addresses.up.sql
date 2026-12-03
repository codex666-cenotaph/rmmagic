-- Addresses the migration target reported (its own IPv4s). The source
-- tries the transfer host first, then these; transfer_host is updated to
-- whichever one worked.
ALTER TABLE cloud_migrations ADD COLUMN IF NOT EXISTS target_addresses text[] NOT NULL DEFAULT '{}';

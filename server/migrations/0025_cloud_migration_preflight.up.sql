-- Pre-flight tests: a 'preflight' migration runs the real transfer path
-- (target prepare, SSH from the source with the one-off key, rsync of a
-- test payload into a scratch folder, verification, clean-up) without
-- touching the tenant. Every step reports named checks.
ALTER TABLE cloud_migrations DROP CONSTRAINT IF EXISTS cloud_migrations_kind_check;
ALTER TABLE cloud_migrations ADD CONSTRAINT cloud_migrations_kind_check
    CHECK (kind IN ('move', 'copy', 'preflight'));

-- [{id, status: ok|warn|fail, label, detail}] in the order first reported.
ALTER TABLE cloud_migrations ADD COLUMN IF NOT EXISTS checks jsonb NOT NULL DEFAULT '[]';

-- A test may run beside the tenant's real move; only real ones are unique.
DROP INDEX IF EXISTS cloud_migrations_active_uq;
CREATE UNIQUE INDEX cloud_migrations_active_uq ON cloud_migrations (cloud_tenant_id)
    WHERE status IN ('queued', 'running') AND kind <> 'preflight';

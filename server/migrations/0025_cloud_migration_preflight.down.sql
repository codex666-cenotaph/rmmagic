DELETE FROM cloud_migrations WHERE kind = 'preflight';
DROP INDEX cloud_migrations_active_uq;
CREATE UNIQUE INDEX cloud_migrations_active_uq ON cloud_migrations (cloud_tenant_id)
    WHERE status IN ('queued', 'running');
ALTER TABLE cloud_migrations DROP COLUMN checks;
ALTER TABLE cloud_migrations DROP CONSTRAINT cloud_migrations_kind_check;
ALTER TABLE cloud_migrations ADD CONSTRAINT cloud_migrations_kind_check CHECK (kind IN ('move', 'copy'));

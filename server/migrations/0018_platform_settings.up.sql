-- Platform-wide settings owned by the operator of this installation (not
-- by any one tenant): the public domain the dashboard and agents use, and
-- whether plain HTTP is redirected to HTTPS. A single global row, no RLS
-- (like agent_releases).
--
-- operator_tenant_id names the tenant whose Owners may change these
-- settings. It is set by the bootstrap command on a privileged connection;
-- the app role cannot change it (column-level grants below), so a tenant
-- Owner cannot promote their own tenant to operator.
CREATE TABLE platform_settings (
    id                 boolean PRIMARY KEY DEFAULT true CHECK (id),
    operator_tenant_id uuid REFERENCES tenants(id),
    public_domain      text NOT NULL DEFAULT '',
    force_https        boolean NOT NULL DEFAULT false,
    hsts               boolean NOT NULL DEFAULT false,
    updated_at         timestamptz NOT NULL DEFAULT now(),
    updated_by         uuid
);

-- Existing installations: the oldest tenant is the operator.
INSERT INTO platform_settings (operator_tenant_id)
SELECT id FROM tenants ORDER BY created_at LIMIT 1;
INSERT INTO platform_settings (id) VALUES (true) ON CONFLICT (id) DO NOTHING;

GRANT SELECT ON platform_settings TO rmm_app;
GRANT UPDATE (public_domain, force_https, hsts, updated_at, updated_by)
    ON platform_settings TO rmm_app;

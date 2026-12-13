-- Software inventory, one row per installed package per device, so the
-- Software page can search and group it across devices (by name, vendor,
-- customer, OS, source). Replaced as a whole on every inventory upload,
-- next to the per-device JSON in inventory_sw.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TABLE device_packages (
    tenant_id    uuid    NOT NULL REFERENCES tenants(id),
    device_id    uuid    NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    name         text    NOT NULL,
    version      text    NOT NULL DEFAULT '',
    arch         text    NOT NULL DEFAULT '',
    vendor       text    NOT NULL DEFAULT '',
    -- dpkg, rpm, snap, flatpak, registry, registry-user, msix, app, brew;
    -- '' from agents that predate the field
    source       text    NOT NULL DEFAULT '',
    category     text    NOT NULL DEFAULT '',
    installed_at date,
    -- a library, runtime or OS component rather than an application
    -- (store.IsSystemPackage); hidden on the Software page by default
    is_system    boolean NOT NULL DEFAULT false
);
CREATE INDEX device_packages_device_idx ON device_packages (device_id);
CREATE INDEX device_packages_tenant_name_idx ON device_packages (tenant_id, lower(name));
CREATE INDEX device_packages_name_trgm_idx ON device_packages USING gin (lower(name) gin_trgm_ops);
CREATE INDEX device_packages_vendor_trgm_idx ON device_packages USING gin (lower(vendor) gin_trgm_ops);

-- Fill it from the inventory already uploaded. The system flag uses the
-- name rules of store.IsSystemPackage (agents this old send no section).
INSERT INTO device_packages (tenant_id, device_id, name, version, arch, vendor, source, category, installed_at, is_system)
SELECT s.tenant_id, s.device_id,
       left(p->>'name', 300), left(coalesce(p->>'version', ''), 200), left(coalesce(p->>'arch', ''), 40),
       '',
       CASE d.os WHEN 'windows' THEN 'registry'
                 WHEN 'linux' THEN CASE WHEN (p->>'version') ~ '-[^-]*el[0-9]' OR (p->>'version') ~ '\.fc[0-9]' THEN 'rpm' ELSE 'dpkg' END
                 ELSE '' END,
       '', NULL,
       CASE WHEN d.os = 'windows' THEN
                 (p->>'name') ~* '^(Microsoft Visual C\+\+ .*Redistributable|Microsoft \.NET .*(Runtime|Host|Targeting)|Windows Software Development Kit|Microsoft Windows Desktop Runtime|Microsoft ASP\.NET Core .*(Runtime|Shared))'
            WHEN d.os = 'linux' THEN
                 (p->>'name') ~ '^(lib|python3?-|perl-|ruby-|golang-|node-|php[0-9.]*-|fonts?-|gir1\.2-|linux-(headers|modules|image|tools|firmware)|xfonts-|language-pack-)'
                 OR (p->>'name') ~ '-(dev|devel|doc|docs|common|data|dbg|dbgsym|libs|locale|l10n|firmware)$'
            ELSE false END
FROM inventory_sw s
JOIN devices d ON d.id = s.device_id
CROSS JOIN LATERAL jsonb_array_elements(s.packages) AS p
WHERE coalesce(p->>'name', '') <> '';

-- Row-level security after the backfill: forced RLS has no policy for
-- the migration role, so it could not insert.
ALTER TABLE device_packages ENABLE ROW LEVEL SECURITY;
ALTER TABLE device_packages FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON device_packages TO rmm_app
    USING (tenant_id = current_tenant_id())
    WITH CHECK (tenant_id = current_tenant_id());
GRANT SELECT, INSERT, DELETE ON device_packages TO rmm_app;

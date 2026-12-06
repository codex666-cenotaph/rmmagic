-- Script version history: every edit snapshots the script as it was, so
-- the library can show earlier versions and restore one. How many earlier
-- versions are kept per script is a tenant setting (keep_versions);
-- older snapshots are pruned.
CREATE TABLE script_versions (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid        NOT NULL REFERENCES tenants(id),
    script_id   uuid        NOT NULL REFERENCES scripts(id) ON DELETE CASCADE,
    version     int         NOT NULL,
    name        text        NOT NULL,
    description text        NOT NULL,
    category    text        NOT NULL DEFAULT '',
    tags        text[]      NOT NULL DEFAULT '{}',
    language    text        NOT NULL,
    body        text        NOT NULL,
    parameters  jsonb       NOT NULL DEFAULT '[]',
    -- who wrote this version, and when it was written (not when it was
    -- replaced)
    author_id   uuid        REFERENCES users(id) ON DELETE SET NULL,
    written_at  timestamptz NOT NULL,
    replaced_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (script_id, version)
);
ALTER TABLE script_versions ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON script_versions USING (tenant_id = current_tenant_id());
GRANT SELECT, INSERT, DELETE ON script_versions TO rmm_app;

-- Who wrote the current version (created_by wrote version 1).
ALTER TABLE scripts ADD COLUMN updated_by uuid REFERENCES users(id) ON DELETE SET NULL;

CREATE TABLE script_settings (
    tenant_id     uuid        PRIMARY KEY REFERENCES tenants(id),
    keep_versions int         NOT NULL DEFAULT 10 CHECK (keep_versions BETWEEN 1 AND 100),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE script_settings ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON script_settings USING (tenant_id = current_tenant_id());
GRANT SELECT, INSERT, UPDATE ON script_settings TO rmm_app;

-- CloudManager environment templates: a library of customer environment
-- setups (compose stack + variables + ports + post-install hook) that a
-- cloud tenant is deployed from. The previously hard-wired Nextcloud +
-- Euro-Office stack becomes the built-in "nextcloud-eurooffice" template,
-- seeded per RMM tenant by the server (cloud.EnsureBuiltinTemplates), so
-- its definition lives in one place: the Go code.

CREATE TABLE cloud_templates (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id     uuid        NOT NULL REFERENCES tenants(id),
    slug          text        NOT NULL CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,40}$'),
    name          text        NOT NULL CHECK (length(trim(name)) > 0),
    description   text        NOT NULL DEFAULT '',
    -- set when the template was seeded from a built-in definition
    builtin_key   text,
    -- docker-compose.yml with ${VAR} references to ports/variables
    compose       text        NOT NULL,
    -- bash run in the tenant folder after `docker compose up` (optional)
    post_install  text        NOT NULL DEFAULT '',
    -- [{key,label,kind,type,default,required,length,env,help}]
    variables     jsonb       NOT NULL DEFAULT '[]',
    -- [{key,label,base,public,health_path}]
    ports         jsonb       NOT NULL DEFAULT '[]',
    data_dirs     text[]      NOT NULL DEFAULT '{}',
    -- bumped on every edit; tenants record the version they last deployed
    version       int         NOT NULL DEFAULT 1,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, slug)
);
ALTER TABLE cloud_templates ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_templates USING (tenant_id = current_tenant_id());

-- Built-ins already seeded for an RMM tenant, so deleting one sticks.
CREATE TABLE cloud_template_seeds (
    tenant_id     uuid        NOT NULL REFERENCES tenants(id),
    builtin_key   text        NOT NULL,
    seeded_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, builtin_key)
);
ALTER TABLE cloud_template_seeds ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_template_seeds USING (tenant_id = current_tenant_id());

-- A tenant is deployed from a template (NULL only for tenants created
-- before templates, until the server backfills the built-in).
ALTER TABLE cloud_tenants
    ADD COLUMN template_id      uuid REFERENCES cloud_templates(id),
    ADD COLUMN template_version int,
    -- non-secret input values; secrets stay in secrets_sealed
    ADD COLUMN variables        jsonb NOT NULL DEFAULT '{}';
CREATE INDEX cloud_tenants_template_idx ON cloud_tenants (template_id);

-- Ports are per template now: one row per allocated port, unique per host.
CREATE TABLE cloud_tenant_ports (
    cloud_tenant_id uuid NOT NULL REFERENCES cloud_tenants(id) ON DELETE CASCADE,
    tenant_id       uuid NOT NULL REFERENCES tenants(id),
    server_id       uuid NOT NULL REFERENCES cloud_servers(id),
    key             text NOT NULL,
    port            int  NOT NULL CHECK (port BETWEEN 1 AND 65535),
    PRIMARY KEY (cloud_tenant_id, key),
    UNIQUE (server_id, port)
);
ALTER TABLE cloud_tenant_ports ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_tenant_ports USING (tenant_id = current_tenant_id());

INSERT INTO cloud_tenant_ports (cloud_tenant_id, tenant_id, server_id, key, port)
    SELECT id, tenant_id, server_id, 'NC_PORT', nextcloud_port FROM cloud_tenants
    UNION ALL SELECT id, tenant_id, server_id, 'OO_PORT', onlyoffice_port FROM cloud_tenants
    UNION ALL SELECT id, tenant_id, server_id, 'DB_PORT', db_port FROM cloud_tenants;
ALTER TABLE cloud_tenants
    DROP COLUMN nextcloud_port,
    DROP COLUMN onlyoffice_port,
    DROP COLUMN db_port;

-- Health is per template port: {KEY: {ok, ms}} plus an overall verdict.
ALTER TABLE cloud_tenant_health
    ADD COLUMN checks  jsonb   NOT NULL DEFAULT '{}',
    ADD COLUMN healthy boolean NOT NULL DEFAULT false;
UPDATE cloud_tenant_health SET
    checks = jsonb_build_object(
        'NC_PORT', jsonb_build_object('ok', nextcloud_reachable, 'ms', nextcloud_ms),
        'OO_PORT', jsonb_build_object('ok', onlyoffice_reachable, 'ms', onlyoffice_ms)),
    healthy = nextcloud_reachable AND onlyoffice_reachable;
ALTER TABLE cloud_tenant_health
    DROP COLUMN nextcloud_reachable,
    DROP COLUMN nextcloud_ms,
    DROP COLUMN onlyoffice_reachable,
    DROP COLUMN onlyoffice_ms,
    DROP COLUMN db_running;

-- Images and port bases now live in templates. The settings columns are
-- kept only so the built-in template is seeded with an MSP's existing
-- customizations; the API no longer reads or writes them otherwise.
COMMENT ON COLUMN cloud_settings.nextcloud_image IS 'legacy: seeds the built-in template';
COMMENT ON COLUMN cloud_settings.onlyoffice_image IS 'legacy: seeds the built-in template';
COMMENT ON COLUMN cloud_settings.db_image IS 'legacy: seeds the built-in template';

GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_templates      TO rmm_app;
GRANT SELECT, INSERT                 ON cloud_template_seeds TO rmm_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_tenant_ports   TO rmm_app;

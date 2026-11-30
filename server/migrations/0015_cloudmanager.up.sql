-- CloudManager: Nextcloud + Euro-Office (OnlyOffice-compatible) hosting on
-- servers managed by the RMM. Where the standalone CloudManager drove each
-- server over SSH, every host-side task here is a server-built script job
-- that the device's RMM agent runs (kind 'cloud_task'), so a cloud server
-- is simply an enrolled device designated as a cloud host. No SSH keys,
-- no inbound access to the servers.
--
-- Naming: "cloud tenant" is one customer's Nextcloud stack on a cloud
-- server; it is unrelated to the RMM's own (MSP) tenant, which owns every
-- row here through tenant_id + RLS like everything else.

-- Cloud task jobs run a server-provided script snapshot with no library
-- script behind it, exactly like agent_upgrade jobs.
ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check
    CHECK (kind IN ('script', 'package_install', 'package_remove', 'agent_upgrade', 'cloud_task'));

ALTER TABLE jobs DROP CONSTRAINT jobs_kind_payload_ck;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_payload_ck CHECK (
    (kind = 'script'
        AND script_id IS NOT NULL AND script_body IS NOT NULL AND language IS NOT NULL)
    OR
    (kind IN ('agent_upgrade', 'cloud_task')
        AND script_id IS NULL AND script_body IS NOT NULL AND language IS NOT NULL)
    OR
    (kind IN ('package_install', 'package_remove') AND spec IS NOT NULL)
);

-- Per-RMM-tenant CloudManager settings (one row, created on first write;
-- absent row = defaults, see store.DefaultCloudSettings).
CREATE TABLE cloud_settings (
    tenant_id          uuid        PRIMARY KEY REFERENCES tenants(id),
    tenant_data_root   text        NOT NULL DEFAULT '/opt/cloudmanager/tenants',
    nextcloud_image    text        NOT NULL DEFAULT 'nextcloud:28-apache',
    onlyoffice_image   text        NOT NULL DEFAULT 'ghcr.io/euro-office/documentserver:latest',
    db_image           text        NOT NULL DEFAULT 'mariadb:10.11',
    nextcloud_port_base int        NOT NULL DEFAULT 8100 CHECK (nextcloud_port_base BETWEEN 1024 AND 65000),
    onlyoffice_port_base int       NOT NULL DEFAULT 8200 CHECK (onlyoffice_port_base BETWEEN 1024 AND 65000),
    db_port_base       int         NOT NULL DEFAULT 13306 CHECK (db_port_base BETWEEN 1024 AND 65000),
    health_interval_s  int         NOT NULL DEFAULT 300 CHECK (health_interval_s BETWEEN 60 AND 86400),
    updated_at         timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE cloud_settings ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_settings USING (tenant_id = current_tenant_id());

-- A cloud server is an RMM device designated to host tenant stacks.
-- Hardware facts are refreshed by a 'probe' cloud task; liveness is the
-- device's own heartbeat.
CREATE TABLE cloud_servers (
    id                 uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id          uuid        NOT NULL REFERENCES tenants(id),
    device_id          uuid        NOT NULL REFERENCES devices(id),
    name               text        NOT NULL CHECK (length(trim(name)) > 0),
    -- address users reach the server's tenant ports at (Nextcloud trusted
    -- domain, overwrite URL and the Euro-Office DocumentServer URL)
    public_host        text        NOT NULL CHECK (public_host ~ '^[A-Za-z0-9][A-Za-z0-9.-]*$'),
    -- overrides cloud_settings.tenant_data_root when set
    data_root          text        CHECK (data_root IS NULL OR data_root ~ '^/[A-Za-z0-9._/-]*$'),
    notes              text        NOT NULL DEFAULT '',
    tags               text[]      NOT NULL DEFAULT '{}',
    -- last probe / health results
    cpu_cores          int,
    ram_gb             double precision,
    disk_gb            double precision,
    disk_used_gb       double precision,
    os_info            text,
    kernel             text,
    docker_version     text,
    docker_containers  int,
    probed_at          timestamptz,
    last_error         text,
    -- worker bookkeeping: when this server's last health sweep was queued
    health_queued_at   timestamptz,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, device_id),
    UNIQUE (tenant_id, name)
);
ALTER TABLE cloud_servers ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_servers USING (tenant_id = current_tenant_id());

-- One customer's Nextcloud + Euro-Office + MariaDB stack on a server.
CREATE TABLE cloud_tenants (
    id                 uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id          uuid        NOT NULL REFERENCES tenants(id),
    server_id          uuid        NOT NULL REFERENCES cloud_servers(id),
    -- slug: used for container names, directories and the compose network
    name               text        NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9-]{1,40}$'),
    display_name       text        NOT NULL CHECK (length(trim(display_name)) > 0),
    admin_email        text        NOT NULL,
    nextcloud_port     int         NOT NULL,
    onlyoffice_port    int         NOT NULL,
    db_port            int         NOT NULL,
    -- sealed with the server master key (secrets.Box), AD bound to the row
    secrets_sealed     bytea       NOT NULL,
    data_path          text        NOT NULL,
    status             text        NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'provisioning', 'running', 'starting', 'stopping',
                          'stopped', 'deprovisioning', 'deprovisioned', 'error')),
    provision_log      text        NOT NULL DEFAULT '',
    last_error         text,
    max_users          int         NOT NULL DEFAULT 50 CHECK (max_users > 0),
    storage_gb         int         NOT NULL DEFAULT 100 CHECK (storage_gb > 0),
    -- the cloud task currently acting on this tenant, if any
    active_job_id      uuid        REFERENCES jobs(id) ON DELETE SET NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name),
    UNIQUE (server_id, nextcloud_port),
    UNIQUE (server_id, onlyoffice_port),
    UNIQUE (server_id, db_port)
);
ALTER TABLE cloud_tenants ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_tenants USING (tenant_id = current_tenant_id());
CREATE INDEX cloud_tenants_server_idx ON cloud_tenants (server_id);

-- Links a job to the cloud operation it performs, so its result can be
-- applied when the agent reports back (see store.ApplyCloudTaskResult).
CREATE TABLE cloud_tasks (
    job_id             uuid        PRIMARY KEY REFERENCES jobs(id),
    tenant_id          uuid        NOT NULL REFERENCES tenants(id),
    server_id          uuid        NOT NULL REFERENCES cloud_servers(id) ON DELETE CASCADE,
    cloud_tenant_id    uuid        REFERENCES cloud_tenants(id) ON DELETE SET NULL,
    action             text        NOT NULL
        CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                          'provision', 'start', 'stop', 'deprovision')),
    -- parsed result for actions whose output is structured (probe/browse/cleanup)
    result             jsonb,
    applied_at         timestamptz,
    created_at         timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE cloud_tasks ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_tasks USING (tenant_id = current_tenant_id());
CREATE INDEX cloud_tasks_server_idx ON cloud_tasks (server_id, created_at DESC);

-- Health history per cloud tenant (pruned by the worker).
CREATE TABLE cloud_tenant_health (
    id                   bigserial   PRIMARY KEY,
    tenant_id            uuid        NOT NULL REFERENCES tenants(id),
    cloud_tenant_id      uuid        NOT NULL REFERENCES cloud_tenants(id) ON DELETE CASCADE,
    checked_at           timestamptz NOT NULL DEFAULT now(),
    nextcloud_reachable  boolean     NOT NULL DEFAULT false,
    nextcloud_ms         double precision,
    onlyoffice_reachable boolean     NOT NULL DEFAULT false,
    onlyoffice_ms        double precision,
    db_running           boolean     NOT NULL DEFAULT false,
    containers           jsonb       NOT NULL DEFAULT '{}'
);
ALTER TABLE cloud_tenant_health ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_tenant_health USING (tenant_id = current_tenant_id());
CREATE INDEX cloud_tenant_health_idx ON cloud_tenant_health (cloud_tenant_id, checked_at DESC);

GRANT SELECT, INSERT, UPDATE         ON cloud_settings      TO rmm_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_servers       TO rmm_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_tenants       TO rmm_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_tasks         TO rmm_app;
GRANT SELECT, INSERT, DELETE         ON cloud_tenant_health TO rmm_app;
GRANT USAGE ON SEQUENCE cloud_tenant_health_id_seq TO rmm_app;

-- Permissions: cloud.read for every built-in role, cloud.manage (runs root
-- scripts on cloud servers) for Owner/Admin. Idempotent back-fill like 0009.
UPDATE roles SET permissions = array_append(permissions, 'cloud.read')
WHERE is_builtin = true AND NOT ('cloud.read' = ANY (permissions));
UPDATE roles SET permissions = array_append(permissions, 'cloud.manage')
WHERE is_builtin = true AND name IN ('Owner', 'Admin')
  AND NOT ('cloud.manage' = ANY (permissions));

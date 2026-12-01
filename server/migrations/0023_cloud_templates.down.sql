ALTER TABLE cloud_tenant_health
    ADD COLUMN nextcloud_reachable  boolean NOT NULL DEFAULT false,
    ADD COLUMN nextcloud_ms         double precision,
    ADD COLUMN onlyoffice_reachable boolean NOT NULL DEFAULT false,
    ADD COLUMN onlyoffice_ms        double precision,
    ADD COLUMN db_running           boolean NOT NULL DEFAULT false;
UPDATE cloud_tenant_health SET
    nextcloud_reachable  = COALESCE((checks->'NC_PORT'->>'ok')::boolean, false),
    nextcloud_ms         = (checks->'NC_PORT'->>'ms')::double precision,
    onlyoffice_reachable = COALESCE((checks->'OO_PORT'->>'ok')::boolean, false),
    onlyoffice_ms        = (checks->'OO_PORT'->>'ms')::double precision,
    db_running           = COALESCE(containers->>'db' = 'running', false);
ALTER TABLE cloud_tenant_health DROP COLUMN checks, DROP COLUMN healthy;

-- Tenants of other templates can't be represented by the old schema.
DELETE FROM cloud_tenants t WHERE NOT EXISTS (
    SELECT 1 FROM cloud_tenant_ports p WHERE p.cloud_tenant_id = t.id AND p.key = 'NC_PORT');
ALTER TABLE cloud_tenants
    ADD COLUMN nextcloud_port  int,
    ADD COLUMN onlyoffice_port int,
    ADD COLUMN db_port         int;
UPDATE cloud_tenants t SET
    nextcloud_port  = (SELECT port FROM cloud_tenant_ports p WHERE p.cloud_tenant_id = t.id AND p.key = 'NC_PORT'),
    onlyoffice_port = COALESCE((SELECT port FROM cloud_tenant_ports p WHERE p.cloud_tenant_id = t.id AND p.key = 'OO_PORT'), 0),
    db_port         = COALESCE((SELECT port FROM cloud_tenant_ports p WHERE p.cloud_tenant_id = t.id AND p.key = 'DB_PORT'), 0);
ALTER TABLE cloud_tenants
    ALTER COLUMN nextcloud_port SET NOT NULL,
    ALTER COLUMN onlyoffice_port SET NOT NULL,
    ALTER COLUMN db_port SET NOT NULL,
    ADD CONSTRAINT cloud_tenants_server_id_nextcloud_port_key UNIQUE (server_id, nextcloud_port),
    ADD CONSTRAINT cloud_tenants_server_id_onlyoffice_port_key UNIQUE (server_id, onlyoffice_port),
    ADD CONSTRAINT cloud_tenants_server_id_db_port_key UNIQUE (server_id, db_port);
DROP TABLE cloud_tenant_ports;

ALTER TABLE cloud_tenants DROP COLUMN template_id, DROP COLUMN template_version, DROP COLUMN variables;
DROP TABLE cloud_template_seeds;
DROP TABLE cloud_templates;

-- CloudManager clusters and tenant domains.
--
-- A cluster groups cloud servers behind one public IP: a Caddy reverse
-- proxy on the cluster's proxy server routes HTTPS requests by host name
-- to <server private address>:<tenant port> and obtains Let's Encrypt
-- certificates for every host name it serves. Tenants then are reached at
-- https://<host> instead of http://<server>:<port>, from a single address.
--
-- The proxy's configuration is desired state: the worker builds it from
-- the cluster's servers, tenants and domains, and pushes it (a
-- 'proxy_sync' cloud task) whenever its hash differs from what the proxy
-- last applied.

CREATE TABLE cloud_clusters (
    id                       uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id                uuid        NOT NULL REFERENCES tenants(id),
    name                     text        NOT NULL CHECK (length(trim(name)) > 0),
    -- the address customers' DNS records point at
    public_ip                text        NOT NULL,
    -- generated host names are <tenant>[-<port>].<base_domain>; the MSP
    -- points *.<base_domain> at public_ip once
    base_domain              text        NOT NULL,
    -- server running the proxy (it may host tenants too)
    proxy_server_id          uuid        REFERENCES cloud_servers(id) ON DELETE SET NULL,
    -- backup policy for tenants provisioned in the cluster
    default_backup_policy_id uuid        REFERENCES cloud_backup_policies(id) ON DELETE SET NULL,
    -- ACME account e-mail (expiry notices) and an optional CA directory
    -- (empty: Let's Encrypt production)
    acme_email               text        NOT NULL DEFAULT '',
    acme_ca                  text        NOT NULL DEFAULT '',
    notes                    text        NOT NULL DEFAULT '',
    -- proxy state: hash of the config the proxy runs, of the last one sent
    applied_hash             text,
    applied_at               timestamptz,
    sync_hash                text,
    sync_at                  timestamptz,
    proxy_error              text,
    caddy_version            text,
    created_at               timestamptz NOT NULL DEFAULT now(),
    updated_at               timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);
-- One cluster per base domain platform-wide: generated host names must
-- not be claimable by two MSPs.
CREATE UNIQUE INDEX cloud_clusters_base_domain_idx ON cloud_clusters (lower(base_domain));
-- A server runs at most one cluster's proxy (one Caddy on ports 80/443).
CREATE UNIQUE INDEX cloud_clusters_proxy_idx ON cloud_clusters (proxy_server_id);
ALTER TABLE cloud_clusters ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_clusters USING (tenant_id = current_tenant_id());

ALTER TABLE cloud_servers
    ADD COLUMN cluster_id      uuid REFERENCES cloud_clusters(id) ON DELETE SET NULL,
    -- address the cluster's proxy reaches this server's tenant ports at
    -- (empty: public_host)
    ADD COLUMN private_address text NOT NULL DEFAULT '';
CREATE INDEX cloud_servers_cluster_idx ON cloud_servers (cluster_id);

-- Host names a tenant's public ports are served at.
--   generated: <tenant>[-<port>].<cluster base domain>, kept in step with
--              the tenant's cluster by the server; always verified.
--   custom:    a customer's own name; served once its DNS checks out:
--              http01 - the name resolves to the cluster's public IP
--              dns01  - _acme-challenge.<name> is a CNAME to the acme-dns
--                       name we registered for it, so the certificate can
--                       be issued before the name points at us.
CREATE TABLE cloud_tenant_domains (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id        uuid        NOT NULL REFERENCES tenants(id),
    cloud_tenant_id  uuid        NOT NULL REFERENCES cloud_tenants(id) ON DELETE CASCADE,
    port_key         text        NOT NULL,
    hostname         text        NOT NULL CHECK (hostname = lower(hostname)),
    kind             text        NOT NULL CHECK (kind IN ('generated', 'custom')),
    validation       text        NOT NULL DEFAULT 'http01' CHECK (validation IN ('http01', 'dns01')),
    status           text        NOT NULL DEFAULT 'pending_dns' CHECK (status IN ('pending_dns', 'verified')),
    -- acme-dns registration (dns01), sealed with the master key
    acmedns_sealed   bytea,
    -- CNAME target the customer points _acme-challenge.<hostname> at
    acmedns_target   text,
    last_checked_at  timestamptz,
    last_error       text,
    verified_at      timestamptz,
    -- when the cluster's proxy first applied a config serving this name
    active_at        timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now()
);
-- Platform-wide: a host name routes to exactly one tenant.
CREATE UNIQUE INDEX cloud_tenant_domains_hostname_idx ON cloud_tenant_domains (hostname);
CREATE INDEX cloud_tenant_domains_tenant_idx ON cloud_tenant_domains (cloud_tenant_id);
ALTER TABLE cloud_tenant_domains ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_tenant_domains USING (tenant_id = current_tenant_id());

-- Hash of how users reach a tenant (URLs, host names, trusted proxies) as
-- its stack was last configured with; a difference has the server push
-- the new addresses into the running stack ('reconfigure').
ALTER TABLE cloud_tenants ADD COLUMN access_hash text;

ALTER TABLE cloud_tasks DROP CONSTRAINT IF EXISTS cloud_tasks_action_check;
ALTER TABLE cloud_tasks ADD CONSTRAINT cloud_tasks_action_check
    CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                      'provision', 'start', 'stop', 'deprovision',
                      'migrate_prepare', 'migrate_sync', 'migrate_final', 'migrate_finalize',
                      'migrate_rollback', 'migrate_revoke', 'migrate_remove_source',
                      'backup', 'backup_check', 'restore',
                      'upgrade', 'manifest', 'discover',
                      'snapshot_ls', 'snapshot_find', 'file_restore',
                      'proxy_sync', 'reconfigure'));

GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_clusters       TO rmm_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_tenant_domains TO rmm_app;

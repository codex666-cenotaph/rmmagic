-- CloudManager: customers with several tenants (one per application).
--
-- cloud_customer_settings: what a customer's tenants share. The domain
-- and admin email prefill new tenants; the domain and customer name also
-- reach each deployed stack (CUSTOMER_DOMAIN, CUSTOMER_NAME).
--
-- Templates declare links: what a stack offers other tenants (provides,
-- e.g. "oidc" from Keycloak, with the ports consumers may reach directly
-- and the values they get) and what it can use (uses, e.g. key SSO for an
-- "oidc" provider).
--
-- cloud_tenant_links binds one use of a tenant to a tenant of the same
-- customer that provides it. Deploys pass the provider's URL, address,
-- ports and values as LINK_<KEY>_*; the host firewall lets the consumer
-- reach the provider's declared ports.
CREATE TABLE cloud_customer_settings (
    customer_id  uuid        PRIMARY KEY REFERENCES customers(id) ON DELETE CASCADE,
    tenant_id    uuid        NOT NULL REFERENCES tenants(id),
    domain       text        NOT NULL DEFAULT '',
    admin_email  text        NOT NULL DEFAULT '',
    updated_at   timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE cloud_customer_settings ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_customer_settings USING (tenant_id = current_tenant_id());

ALTER TABLE cloud_templates
    ADD COLUMN provides jsonb NOT NULL DEFAULT '[]',
    ADD COLUMN uses     jsonb NOT NULL DEFAULT '[]';

CREATE TABLE cloud_tenant_links (
    cloud_tenant_id uuid        NOT NULL REFERENCES cloud_tenants(id) ON DELETE CASCADE,
    tenant_id       uuid        NOT NULL REFERENCES tenants(id),
    key             text        NOT NULL CHECK (key ~ '^[A-Z][A-Z0-9_]{0,19}$'),
    target_id       uuid        NOT NULL REFERENCES cloud_tenants(id) ON DELETE CASCADE,
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (cloud_tenant_id, key),
    CHECK (cloud_tenant_id <> target_id)
);
ALTER TABLE cloud_tenant_links ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cloud_tenant_links USING (tenant_id = current_tenant_id());
CREATE INDEX cloud_tenant_links_target_idx ON cloud_tenant_links (target_id);

GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_customer_settings TO rmm_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_tenant_links      TO rmm_app;

-- Remote access (ScreenConnect) integration: a per-tenant URL template for
-- the "Remote control" button on devices. {$INVENTORY_NUMBER} in the
-- template is replaced by the device's name as registered in ScreenConnect
-- (its hostname). An empty template hides the buttons. One row per tenant;
-- no row = the default template below.
CREATE TABLE remote_access_settings (
    tenant_id         uuid PRIMARY KEY REFERENCES tenants(id),
    screenconnect_url text NOT NULL DEFAULT 'https://help.knoworries.nl/Host#Access/All%20Machines/{$INVENTORY_NUMBER}',
    updated_at        timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE remote_access_settings ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON remote_access_settings USING (tenant_id = current_tenant_id());
GRANT SELECT, INSERT, UPDATE ON remote_access_settings TO rmm_app;

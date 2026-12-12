DROP TABLE IF EXISTS cloud_tenant_links;
ALTER TABLE cloud_templates DROP COLUMN IF EXISTS provides, DROP COLUMN IF EXISTS uses;
DROP TABLE IF EXISTS cloud_customer_settings;

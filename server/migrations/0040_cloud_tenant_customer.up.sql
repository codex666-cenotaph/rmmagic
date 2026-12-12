-- CloudManager: a tenant (one application stack) belongs to an RMM
-- customer, so one customer's Nextcloud, mail and Keycloak tenants group
-- together. Optional; deleting the customer unassigns its tenants.
ALTER TABLE cloud_tenants
    ADD COLUMN customer_id uuid REFERENCES customers(id) ON DELETE SET NULL;
CREATE INDEX cloud_tenants_customer_idx ON cloud_tenants (customer_id);

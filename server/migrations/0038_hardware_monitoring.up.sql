-- Out-of-band hardware monitoring through BMCs (HPE iLO, Redfish).
--
-- A collector is a separate, unprivileged program (rmmcollector) on a
-- host in the out-of-band network. It is not a device: it cannot run
-- scripts or shells, it only fetches the BMC targets assigned to it and
-- uploads hardware snapshots. It enrolls with its own kind of
-- enrollment token and signs every request with its Ed25519 key.
--
-- bmc_targets: one BMC each. The password is sealed with the master
--   key; it reaches the collector sealed again to the collector's
--   X25519 key, and only once the BMC's TLS certificate is pinned.
-- bmc_snapshots: the latest snapshot per target. device_id on the
--   target links the BMC to the agent device of the same machine
--   (matched by serial number / SMBIOS UUID, or set by hand), so
--   hardware alerts fire on that device.

ALTER TABLE enrollment_tokens
    ADD COLUMN kind text NOT NULL DEFAULT 'agent' CHECK (kind IN ('agent', 'collector'));

DROP FUNCTION auth_lookup_enrollment_token(bytea);
CREATE FUNCTION auth_lookup_enrollment_token(p_token_hash bytea)
RETURNS TABLE (
    token_id uuid, tenant_id uuid, site_id uuid,
    expires_at timestamptz, max_uses integer, use_count integer, revoked_at timestamptz,
    kind text
)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT t.id, t.tenant_id, t.site_id, t.expires_at, t.max_uses, t.use_count, t.revoked_at, t.kind
    FROM enrollment_tokens t WHERE t.token_hash = p_token_hash
$$;
REVOKE ALL ON FUNCTION auth_lookup_enrollment_token(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION auth_lookup_enrollment_token(bytea) TO rmm_app;

CREATE TABLE collectors (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid NOT NULL REFERENCES tenants(id),
    site_id      uuid NOT NULL REFERENCES sites(id),
    name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 253),
    hostname     text NOT NULL DEFAULT '',
    machine_id   text NOT NULL DEFAULT '',
    os           text NOT NULL DEFAULT '',
    arch         text NOT NULL DEFAULT '',
    version      text NOT NULL DEFAULT '',
    pubkey       bytea NOT NULL CHECK (length(pubkey) = 32),
    box_pubkey   bytea NOT NULL CHECK (length(box_pubkey) = 32),
    status       text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'revoked')),
    last_seen_at timestamptz,
    last_ip      text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    revoked_at   timestamptz
);
CREATE INDEX collectors_tenant_idx ON collectors (tenant_id);

CREATE TABLE bmc_targets (
    id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id            uuid NOT NULL REFERENCES tenants(id),
    collector_id         uuid REFERENCES collectors(id) ON DELETE SET NULL,
    name                 text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    address              text NOT NULL CHECK (length(address) BETWEEN 1 AND 260),
    username             text NOT NULL CHECK (length(username) BETWEEN 1 AND 128),
    password_sealed      bytea NOT NULL,
    tls_fingerprint      text NOT NULL DEFAULT '' CHECK (tls_fingerprint ~ '^([0-9a-f]{64})?$'),
    observed_fingerprint text NOT NULL DEFAULT '' CHECK (observed_fingerprint ~ '^([0-9a-f]{64})?$'),
    device_id            uuid REFERENCES devices(id) ON DELETE SET NULL,
    -- true: device_id was set by hand and is never re-matched.
    device_pinned        boolean NOT NULL DEFAULT false,
    match_note           text NOT NULL DEFAULT '',
    enabled              boolean NOT NULL DEFAULT true,
    poll_interval_s      integer NOT NULL DEFAULT 60 CHECK (poll_interval_s BETWEEN 30 AND 3600),
    created_by           uuid,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX bmc_targets_tenant_idx ON bmc_targets (tenant_id);
CREATE INDEX bmc_targets_collector_idx ON bmc_targets (collector_id);
-- One BMC per device: hardware alerts are keyed by device.
CREATE UNIQUE INDEX bmc_targets_device_uniq ON bmc_targets (device_id) WHERE device_id IS NOT NULL;

CREATE TABLE bmc_snapshots (
    target_id     uuid PRIMARY KEY REFERENCES bmc_targets(id) ON DELETE CASCADE,
    tenant_id     uuid NOT NULL REFERENCES tenants(id),
    collector_id  uuid,
    status        text NOT NULL CHECK (status IN ('ok', 'error')),
    error         text NOT NULL DEFAULT '',
    serial_number text NOT NULL DEFAULT '',
    system_uuid   text NOT NULL DEFAULT '',
    model         text NOT NULL DEFAULT '',
    health        text NOT NULL DEFAULT '',
    power_state   text NOT NULL DEFAULT '',
    data          jsonb NOT NULL DEFAULT '{}',
    collected_at  timestamptz NOT NULL,
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX bmc_snapshots_tenant_idx ON bmc_snapshots (tenant_id);

ALTER TABLE alerts DROP CONSTRAINT alerts_rule_type_check;
ALTER TABLE alerts ADD CONSTRAINT alerts_rule_type_check
    CHECK (rule_type IN ('cpu_pct','mem_pct','disk_pct','offline','service_down','docker','kubernetes','hardware'));

GRANT SELECT, INSERT, UPDATE, DELETE ON collectors, bmc_targets, bmc_snapshots TO rmm_app;

DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['collectors', 'bmc_targets', 'bmc_snapshots'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format(
            'CREATE POLICY tenant_isolation ON %I TO rmm_app
             USING (tenant_id = current_tenant_id())
             WITH CHECK (tenant_id = current_tenant_id())', t);
    END LOOP;
END
$$;

-- Pre-tenant lookup for collector request signatures.
CREATE FUNCTION auth_lookup_collector(p_collector_id uuid)
RETURNS TABLE (tenant_id uuid, status text, pubkey bytea)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT c.tenant_id, c.status, c.pubkey FROM collectors c WHERE c.id = p_collector_id
$$;
REVOKE ALL ON FUNCTION auth_lookup_collector(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION auth_lookup_collector(uuid) TO rmm_app;

-- Collectors appear in the audit log as actors (enrollment).
ALTER TABLE audit_log DROP CONSTRAINT audit_log_actor_type_check;
ALTER TABLE audit_log ADD CONSTRAINT audit_log_actor_type_check
    CHECK (actor_type IN ('user', 'api_token', 'device', 'system', 'collector'));

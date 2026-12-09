DELETE FROM audit_log WHERE actor_type = 'collector';
ALTER TABLE audit_log DROP CONSTRAINT audit_log_actor_type_check;
ALTER TABLE audit_log ADD CONSTRAINT audit_log_actor_type_check
    CHECK (actor_type IN ('user', 'api_token', 'device', 'system'));
DROP FUNCTION IF EXISTS auth_lookup_collector(uuid);
DELETE FROM alerts WHERE rule_type = 'hardware';
ALTER TABLE alerts DROP CONSTRAINT alerts_rule_type_check;
ALTER TABLE alerts ADD CONSTRAINT alerts_rule_type_check
    CHECK (rule_type IN ('cpu_pct','mem_pct','disk_pct','offline','service_down','docker','kubernetes'));
DROP TABLE bmc_snapshots;
DROP TABLE bmc_targets;
DROP TABLE collectors;

DROP FUNCTION auth_lookup_enrollment_token(bytea);
CREATE FUNCTION auth_lookup_enrollment_token(p_token_hash bytea)
RETURNS TABLE (
    token_id uuid, tenant_id uuid, site_id uuid,
    expires_at timestamptz, max_uses integer, use_count integer, revoked_at timestamptz
)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT t.id, t.tenant_id, t.site_id, t.expires_at, t.max_uses, t.use_count, t.revoked_at
    FROM enrollment_tokens t WHERE t.token_hash = p_token_hash
$$;
REVOKE ALL ON FUNCTION auth_lookup_enrollment_token(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION auth_lookup_enrollment_token(bytea) TO rmm_app;

DELETE FROM enrollment_tokens WHERE kind = 'collector';
ALTER TABLE enrollment_tokens DROP COLUMN kind;

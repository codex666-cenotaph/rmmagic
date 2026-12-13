-- Undo 0047: unsigned app.tenant_id, unguarded auth lookups.

DO $$
DECLARE
    p record;
    q text;
    c text;
    stmt text;
BEGIN
    FOR p IN
        SELECT schemaname, tablename, policyname, qual, with_check FROM pg_policies
        WHERE schemaname = 'public'
          AND (qual LIKE '%SELECT current_tenant_id()%' OR with_check LIKE '%SELECT current_tenant_id()%')
    LOOP
        q := replace(p.qual, '( SELECT current_tenant_id() AS current_tenant_id)', 'current_tenant_id()');
        c := replace(p.with_check, '( SELECT current_tenant_id() AS current_tenant_id)', 'current_tenant_id()');
        stmt := format('ALTER POLICY %I ON %I.%I', p.policyname, p.schemaname, p.tablename);
        IF q IS NOT NULL THEN stmt := stmt || format(' USING (%s)', q); END IF;
        IF c IS NOT NULL THEN stmt := stmt || format(' WITH CHECK (%s)', c); END IF;
        EXECUTE stmt;
    END LOOP;
END
$$;

CREATE OR REPLACE FUNCTION current_tenant_id() RETURNS uuid
    LANGUAGE sql STABLE SECURITY INVOKER RESET search_path
    AS $$ SELECT nullif(current_setting('app.tenant_id', true), '')::uuid $$;

CREATE OR REPLACE FUNCTION auth_lookup_user(p_email citext)
RETURNS TABLE (user_id uuid, tenant_id uuid, password_hash text,
               mfa_enabled boolean, status text, tenant_status text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT u.id, u.tenant_id, u.password_hash, u.mfa_enabled, u.status, t.status
    FROM users u JOIN tenants t ON t.id = u.tenant_id
    WHERE u.email = p_email
$$;

CREATE OR REPLACE FUNCTION auth_lookup_session(p_token_hash bytea)
RETURNS TABLE (tenant_id uuid, user_id uuid, mfa_passed boolean, expires_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT s.tenant_id, s.user_id, s.mfa_passed, s.expires_at
    FROM sessions s
    WHERE s.token_hash = p_token_hash AND s.expires_at > now()
$$;

CREATE OR REPLACE FUNCTION auth_lookup_api_token(p_token_hash bytea)
RETURNS TABLE (token_id uuid, tenant_id uuid, user_id uuid, permissions text[],
               scope_type text, scope_id uuid, expires_at timestamptz, revoked_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT t.id, t.tenant_id, t.user_id, t.permissions,
           t.scope_type, t.scope_id, t.expires_at, t.revoked_at
    FROM api_tokens t
    WHERE t.token_hash = p_token_hash
$$;

CREATE OR REPLACE FUNCTION auth_lookup_device(p_device_id uuid)
RETURNS TABLE (tenant_id uuid, status text, pubkey bytea)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT d.tenant_id, d.status, c.pubkey
    FROM devices d
    JOIN device_credentials c ON c.device_id = d.id AND c.revoked_at IS NULL
    WHERE d.id = p_device_id
$$;

CREATE OR REPLACE FUNCTION auth_lookup_collector(p_collector_id uuid)
RETURNS TABLE (tenant_id uuid, status text, pubkey bytea)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT c.tenant_id, c.status, c.pubkey FROM collectors c WHERE c.id = p_collector_id
$$;

CREATE OR REPLACE FUNCTION auth_lookup_enrollment_token(p_token_hash bytea)
RETURNS TABLE (token_id uuid, tenant_id uuid, site_id uuid, expires_at timestamptz,
               max_uses integer, use_count integer, revoked_at timestamptz, kind text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT t.id, t.tenant_id, t.site_id, t.expires_at, t.max_uses, t.use_count, t.revoked_at, t.kind
    FROM enrollment_tokens t WHERE t.token_hash = p_token_hash
$$;

DROP FUNCTION db_system_context();
DROP FUNCTION db_context_state();
DROP FUNCTION db_context_ok(text, text, text);
DROP TABLE db_context_key;

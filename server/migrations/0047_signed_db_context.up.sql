-- Signed database context (security finding RMM-18).
--
-- Row-level security keys every tenant table on app.tenant_id, a setting
-- any SQL in a session can change, and the auth_lookup_* functions return
-- secrets (password hashes, session and token rows) to whoever calls them.
-- So SQL injected into any query could switch to another tenant, or read
-- every password hash, despite RLS.
--
-- From here the server signs what it sets, with a key rmm_app cannot read:
--   app.tenant_id + app.tenant_sig  = hex(HMAC-SHA256(key, 'tenant:<uuid>'))
--   app.system_sig                  = hex(HMAC-SHA256(key, 'system:'))
-- current_tenant_id() honours app.tenant_id only with a valid signature
-- (otherwise NULL: every policy fails closed), and auth_lookup_* return
-- rows only in a transaction carrying the system signature (Store.System).
--
-- The key is derived from the app role's password (store.DeriveContextKey)
-- and written by `rmmserver provision-app-role` on every deploy. Until a key
-- is written, nothing is checked: an existing install behaves as before
-- until its next deploy provisions one.

CREATE TABLE db_context_key (
    id         boolean     PRIMARY KEY DEFAULT true CHECK (id),
    key        bytea       NOT NULL CHECK (length(key) = 32),
    updated_at timestamptz NOT NULL DEFAULT now()
);
-- Owner only: no grant to rmm_app, and RLS with no policy as a second lock.
REVOKE ALL ON db_context_key FROM PUBLIC;
ALTER TABLE db_context_key ENABLE ROW LEVEL SECURITY;
ALTER TABLE db_context_key FORCE ROW LEVEL SECURITY;

-- db_context_ok reports whether p_sig signs p_kind:p_val. True when no key
-- has been provisioned (signing off).
CREATE FUNCTION db_context_ok(p_kind text, p_val text, p_sig text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT k.key IS NULL OR coalesce(p_sig, '') =
           encode(hmac(convert_to(p_kind || ':' || coalesce(p_val, ''), 'UTF8'), k.key, 'sha256'), 'hex')
    FROM (SELECT (SELECT key FROM db_context_key WHERE id) AS key) k
$$;

-- db_context_state lets the server check at start-up that it signs with the
-- provisioned key: 'off' (no key), 'valid' or 'invalid' for this
-- transaction's app.system_sig.
CREATE FUNCTION db_context_state() RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT CASE
        WHEN NOT EXISTS (SELECT FROM db_context_key) THEN 'off'
        WHEN db_context_ok('system', '', current_setting('app.system_sig', true)) THEN 'valid'
        ELSE 'invalid' END
$$;

CREATE FUNCTION db_system_context() RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$ SELECT db_context_ok('system', '', current_setting('app.system_sig', true)) $$;

REVOKE ALL ON FUNCTION db_context_ok(text, text, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION db_context_state() FROM PUBLIC;
REVOKE ALL ON FUNCTION db_system_context() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION db_context_state() TO rmm_app;

CREATE OR REPLACE FUNCTION current_tenant_id() RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT CASE WHEN db_context_ok('tenant', v, current_setting('app.tenant_sig', true))
                THEN v::uuid END
    FROM (SELECT nullif(current_setting('app.tenant_id', true), '') AS v) s
$$;

-- Pre-authentication lookups: only inside a signed system transaction.
CREATE OR REPLACE FUNCTION auth_lookup_user(p_email citext)
RETURNS TABLE (user_id uuid, tenant_id uuid, password_hash text,
               mfa_enabled boolean, status text, tenant_status text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT u.id, u.tenant_id, u.password_hash, u.mfa_enabled, u.status, t.status
    FROM users u JOIN tenants t ON t.id = u.tenant_id
    WHERE u.email = p_email AND db_system_context()
$$;

CREATE OR REPLACE FUNCTION auth_lookup_session(p_token_hash bytea)
RETURNS TABLE (tenant_id uuid, user_id uuid, mfa_passed boolean, expires_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT s.tenant_id, s.user_id, s.mfa_passed, s.expires_at
    FROM sessions s
    WHERE s.token_hash = p_token_hash AND s.expires_at > now() AND db_system_context()
$$;

CREATE OR REPLACE FUNCTION auth_lookup_api_token(p_token_hash bytea)
RETURNS TABLE (token_id uuid, tenant_id uuid, user_id uuid, permissions text[],
               scope_type text, scope_id uuid, expires_at timestamptz, revoked_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT t.id, t.tenant_id, t.user_id, t.permissions,
           t.scope_type, t.scope_id, t.expires_at, t.revoked_at
    FROM api_tokens t
    WHERE t.token_hash = p_token_hash AND db_system_context()
$$;

CREATE OR REPLACE FUNCTION auth_lookup_device(p_device_id uuid)
RETURNS TABLE (tenant_id uuid, status text, pubkey bytea)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT d.tenant_id, d.status, c.pubkey
    FROM devices d
    JOIN device_credentials c ON c.device_id = d.id AND c.revoked_at IS NULL
    WHERE d.id = p_device_id AND db_system_context()
$$;

CREATE OR REPLACE FUNCTION auth_lookup_collector(p_collector_id uuid)
RETURNS TABLE (tenant_id uuid, status text, pubkey bytea)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT c.tenant_id, c.status, c.pubkey FROM collectors c
    WHERE c.id = p_collector_id AND db_system_context()
$$;

CREATE OR REPLACE FUNCTION auth_lookup_enrollment_token(p_token_hash bytea)
RETURNS TABLE (token_id uuid, tenant_id uuid, site_id uuid, expires_at timestamptz,
               max_uses integer, use_count integer, revoked_at timestamptz, kind text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public
AS $$
    SELECT t.id, t.tenant_id, t.site_id, t.expires_at, t.max_uses, t.use_count, t.revoked_at, t.kind
    FROM enrollment_tokens t
    WHERE t.token_hash = p_token_hash AND db_system_context()
$$;

-- current_tenant_id() now does an HMAC, and a function call in a policy is
-- evaluated per row. Wrapped in a scalar subquery it becomes an InitPlan,
-- evaluated once per query. Rewrite every policy that calls it.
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
          AND (qual LIKE '%current_tenant_id()%' OR with_check LIKE '%current_tenant_id()%')
    LOOP
        q := replace(p.qual, 'current_tenant_id()', '(SELECT current_tenant_id())');
        c := replace(p.with_check, 'current_tenant_id()', '(SELECT current_tenant_id())');
        stmt := format('ALTER POLICY %I ON %I.%I', p.policyname, p.schemaname, p.tablename);
        IF q IS NOT NULL THEN stmt := stmt || format(' USING (%s)', q); END IF;
        IF c IS NOT NULL THEN stmt := stmt || format(' WITH CHECK (%s)', c); END IF;
        EXECUTE stmt;
    END LOOP;
END
$$;

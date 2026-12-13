package api

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// SQL running as rmm_app (say, injected into a query) must not be able to
// pick another tenant by setting app.tenant_id, nor call the auth lookups
// outside a signed System transaction (RMM-18, migration 0047).
func TestAPIIntegrationSignedDBContext(t *testing.T) {
	dsn := os.Getenv("RMM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("RMM_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	priv, err := store.Open(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer priv.Close()
	applyMigrations(t, ctx, priv)

	app, err := openAppStore(ctx, dsn, priv)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	// Bootstrap on the owner after the key exists: it must sign too.
	tenantA, err := bootstrap.Run(ctx, priv, bootstrap.Input{
		TenantName: "Ctx Alpha", Slug: "ctx-alpha", Email: "owner@ctx-alpha.test", Password: "alpha-owner-pass-1"})
	if err != nil {
		t.Fatal(err)
	}
	tenantB, err := bootstrap.Run(ctx, priv, bootstrap.Input{
		TenantName: "Ctx Beta", Slug: "ctx-beta", Email: "owner@ctx-beta.test", Password: "beta-owner-pass-12"})
	if err != nil {
		t.Fatal(err)
	}

	if state, err := app.ContextState(ctx); err != nil || state != "valid" {
		t.Fatalf("ContextState = %q, %v; want valid", state, err)
	}
	wrong, err := store.OpenAs(ctx, dsn, "rmm_app", testAppDBPassword)
	if err != nil {
		t.Fatal(err)
	}
	wrong.SetContextKey(store.DeriveContextKey("some-other-password"))
	if state, err := wrong.ContextState(ctx); err != nil || state != "invalid" {
		t.Errorf("ContextState with the wrong key = %q, %v; want invalid", state, err)
	}
	wrong.Close()

	// The legitimate paths still work.
	var seen int
	if err := app.WithTenant(ctx, tenantA, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM users").Scan(&seen)
	}); err != nil || seen != 1 {
		t.Fatalf("signed WithTenant sees %d users (err %v), want 1", seen, err)
	}
	if err := app.System(ctx, func(tx pgx.Tx) error {
		_, err := store.LookupUserByEmail(ctx, tx, "owner@ctx-beta.test")
		return err
	}); err != nil {
		t.Fatalf("signed System lookup failed: %v", err)
	}

	countAs := func(sqlSetup string, args ...any) (users int, lookup int) {
		t.Helper()
		if err := app.WithTenant(ctx, tenantA, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, sqlSetup, args...); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM users WHERE email = 'owner@ctx-beta.test'").Scan(&users); err != nil {
				return err
			}
			return tx.QueryRow(ctx, "SELECT count(*) FROM auth_lookup_user('owner@ctx-beta.test')").Scan(&lookup)
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	idB := tenantB.String()
	sigA := store.SignContext(store.DeriveContextKey(testAppDBPassword), "tenant", tenantA.String())
	attacks := []struct {
		name string
		sql  string
		args []any
	}{
		{"unsigned tenant switch", "SELECT set_config('app.tenant_id', $1, true)", []any{idB}},
		{"forged signature", "SELECT set_config('app.tenant_id', $1, true), set_config('app.tenant_sig', $2, true)",
			[]any{idB, strings.Repeat("0", 64)}},
		{"tenant A's signature reused for B", "SELECT set_config('app.tenant_id', $1, true), set_config('app.tenant_sig', $2, true)",
			[]any{idB, sigA}},
		{"upper-case tenant id", "SELECT set_config('app.tenant_id', $1, true)", []any{strings.ToUpper(idB)}},
		{"system signature guessed", "SELECT set_config('app.system_sig', $1, true)", []any{strings.Repeat("a", 64)}},
		{"session-level setting", "SELECT set_config('app.tenant_id', $1, false)", []any{idB}},
	}
	for _, a := range attacks {
		users, lookup := countAs(a.sql, a.args...)
		if users != 0 || lookup != 0 {
			t.Errorf("%s: saw %d of tenant B's users and %d auth_lookup_user rows; want 0", a.name, users, lookup)
		}
	}

	// The key itself is out of reach.
	if err := app.System(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "SELECT key FROM db_context_key")
		return err
	}); err == nil {
		t.Error("rmm_app can read db_context_key")
	}
	for _, stmt := range []string{
		"DELETE FROM db_context_key",
		"SELECT db_context_ok('tenant', '" + uuid.NewString() + "', '')",
	} {
		if err := app.System(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, stmt); return err }); err == nil {
			t.Errorf("rmm_app may run %q", stmt)
		}
	}

	// Every policy evaluates the signature check once per query (as an
	// InitPlan), not per row: a new migration must wrap the call too.
	var bare []string
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT tablename || '.' || policyname FROM pg_policies
			WHERE schemaname = 'public' AND
			      (replace(coalesce(qual, ''), 'SELECT current_tenant_id()', '') LIKE '%current_tenant_id()%' OR
			       replace(coalesce(with_check, ''), 'SELECT current_tenant_id()', '') LIKE '%current_tenant_id()%')`)
		if err != nil {
			return err
		}
		bare, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(bare) > 0 {
		t.Errorf("policies call current_tenant_id() directly; write (SELECT current_tenant_id()): %v", bare)
	}
}

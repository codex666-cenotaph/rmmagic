package api

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

const testAppDBPassword = "rmm-app-test-password"

// openAppStore opens the pool the integration tests run the API on the way
// the server does in production: it lets rmm_app log in and stores the
// database context signing key (on the owner connection priv, as the
// container entrypoint does), then connects as rmm_app directly, so no SET
// ROLE is involved, and signs every transaction's context (migration 0047).
// priv signs with the same key.
func openAppStore(ctx context.Context, dsn string, priv *store.Store) (*store.Store, error) {
	key := store.DeriveContextKey(testAppDBPassword)
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		if err := store.ProvisionAppRole(ctx, tx, "rmm_app", testAppDBPassword); err != nil {
			return err
		}
		return store.ProvisionContextKey(ctx, tx, key)
	}); err != nil {
		return nil, err
	}
	priv.SetContextKey(key)
	st, err := store.OpenAs(ctx, dsn, "rmm_app", testAppDBPassword)
	if err != nil {
		return nil, err
	}
	st.SetContextKey(key)
	return st, nil
}

// The runtime connection must not be able to leave row-level security:
// it logs in as rmm_app, which is no superuser, has no BYPASSRLS, does not
// own the tables and cannot switch to a role that does (RMM-08).
func TestAPIIntegrationAppRoleCannotEscapeRLS(t *testing.T) {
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

	var owner string
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT current_user::text").Scan(&owner)
	}); err != nil {
		t.Fatal(err)
	}
	tenantA, err := bootstrap.Run(ctx, priv, bootstrap.Input{
		TenantName: "Role Alpha", Slug: "role-alpha", Email: "owner@role-alpha.test", Password: "alpha-owner-pass-1"})
	if err != nil {
		t.Fatal(err)
	}
	tenantB, err := bootstrap.Run(ctx, priv, bootstrap.Input{
		TenantName: "Role Beta", Slug: "role-beta", Email: "owner@role-beta.test", Password: "beta-owner-pass-12"})
	if err != nil {
		t.Fatal(err)
	}

	// Provisioning refuses weak passwords and the owner role itself.
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		return store.ProvisionAppRole(ctx, tx, "rmm_app", "short")
	}); err == nil {
		t.Fatal("ProvisionAppRole accepted a short password")
	}
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		return store.ProvisionAppRole(ctx, tx, owner, testAppDBPassword)
	}); err == nil {
		t.Fatal("ProvisionAppRole accepted the owner role")
	}

	// Provisioning twice is fine (every container start does it).
	app, err := openAppStore(ctx, dsn, priv)
	if err != nil {
		t.Fatal(err)
	}
	app.Close()
	app, err = openAppStore(ctx, dsn, priv)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	user, problems, err := app.RoleProblems(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if user != "rmm_app" || len(problems) != 0 {
		t.Fatalf("runtime login = %s, problems %v; want rmm_app without problems", user, problems)
	}

	// The legacy owner + SET ROLE connection is what the check exists for.
	legacy, err := store.Open(ctx, dsn, "rmm_app")
	if err != nil {
		t.Fatal(err)
	}
	if _, problems, err := legacy.RoleProblems(ctx); err != nil || len(problems) == 0 {
		t.Errorf("owner + SET ROLE connection passed the role check (problems %v, err %v)", problems, err)
	}
	legacy.Close()

	// RESET ROLE leaves the session as rmm_app: there is no other role.
	if err := app.System(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		var cur string
		var super, bypass bool
		if err := tx.QueryRow(ctx, `SELECT current_user::text, rolsuper, rolbypassrls
			FROM pg_roles WHERE rolname = current_user`).Scan(&cur, &super, &bypass); err != nil {
			return err
		}
		if cur != "rmm_app" || super || bypass {
			t.Errorf("after RESET ROLE: current_user %s super %v bypassrls %v", cur, super, bypass)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Statements that would leave RLS must be refused.
	denied := map[string]string{
		"SET ROLE owner":        "SET ROLE " + pgx.Identifier{owner}.Sanitize(),
		"SET SESSION AUTH":      "SET SESSION AUTHORIZATION " + pgx.Identifier{owner}.Sanitize(),
		"disable RLS":           "ALTER TABLE users DISABLE ROW LEVEL SECURITY",
		"drop policy":           "DROP POLICY tenant_isolation ON users",
		"create table":          "CREATE TABLE rmm_app_probe (id int)",
		"grant self bypassrls":  "ALTER ROLE rmm_app BYPASSRLS",
		"grant self owner role": "GRANT " + pgx.Identifier{owner}.Sanitize() + " TO rmm_app",
		"set superuser setting": "SET session_replication_role = replica",
	}
	for name, sql := range denied {
		err := app.System(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql)
			return err
		})
		var pgErr *pgconn.PgError
		if err == nil {
			t.Errorf("%s: %q succeeded as rmm_app", name, sql)
		} else if !errors.As(err, &pgErr) {
			t.Errorf("%s: unexpected error %v", name, err)
		}
	}

	count := func(tx pgx.Tx, sql string, args ...any) int {
		t.Helper()
		var n int
		if err := tx.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}

	// Without app.tenant_id nothing tenant-scoped is visible, even after
	// RESET ROLE; the owner sees both tenants.
	if err := app.System(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		for _, table := range []string{"tenants", "users", "roles", "role_assignments"} {
			if n := count(tx, "SELECT count(*) FROM "+table); n != 0 {
				t.Errorf("rmm_app without tenant sees %d rows in %s", n, table)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		if n := count(tx, "SELECT count(*) FROM users"); n != 2 {
			t.Errorf("owner sees %d users, want 2", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Scoped to tenant A, only tenant A's rows are visible, and rows for
	// tenant B cannot be written.
	if err := app.WithTenant(ctx, tenantA, func(tx pgx.Tx) error {
		if n := count(tx, "SELECT count(*) FROM users"); n != 1 {
			t.Errorf("tenant A sees %d users, want 1", n)
		}
		if n := count(tx, "SELECT count(*) FROM users WHERE tenant_id = $1", tenantB); n != 0 {
			t.Errorf("tenant A sees %d of tenant B's users", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	err = app.WithTenant(ctx, tenantA, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO customers (tenant_id, name) VALUES ($1, 'cross-tenant')", tenantB)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Errorf("insert into another tenant: err = %v, want a row-level security violation", err)
	}

	// The SECURITY DEFINER pre-tenant lookups still work for rmm_app.
	if err := app.System(ctx, func(tx pgx.Tx) error {
		if n := count(tx, "SELECT count(*) FROM auth_lookup_user('owner@role-beta.test')"); n != 1 {
			t.Errorf("auth_lookup_user returned %d rows, want 1", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

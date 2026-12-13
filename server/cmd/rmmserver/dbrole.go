package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Database credentials
//
//	RMM_DATABASE_URL      owner (migration) connection: migrate, fix-migration-history,
//	                      provision-app-role and bootstrap use it
//	RMM_APP_ROLE          restricted role the server runs as (default rmm_app)
//	RMM_APP_DB_PASSWORD   that role's password; provision-app-role sets it, and
//	                      the server logs in as RMM_APP_ROLE with it, to the
//	                      host and database of RMM_DATABASE_URL
//	RMM_APP_DATABASE_URL  optional full runtime DSN instead, for a login role
//	                      you manage yourself (provision-app-role leaves it alone)
//
// With neither RMM_APP_DB_PASSWORD nor RMM_APP_DATABASE_URL the server
// falls back to the old behaviour, connecting as the owner and switching
// with SET ROLE, and warns: row-level security can then be escaped with
// RESET ROLE by any SQL that runs in its sessions.

// runProvisionAppRole lets RMM_APP_ROLE log in with RMM_APP_DB_PASSWORD
// and strips it of privileges that bypass row-level security. Run by the
// container entrypoint after the migrations, on the owner connection.
func runProvisionAppRole(log *slog.Logger) {
	role := envOr("RMM_APP_ROLE", "rmm_app")
	password := os.Getenv("RMM_APP_DB_PASSWORD")
	if os.Getenv("RMM_APP_DATABASE_URL") != "" {
		log.Info("provision-app-role: RMM_APP_DATABASE_URL is set; its login role is managed outside rmmagic")
		return
	}
	if password == "" {
		log.Warn("provision-app-role: RMM_APP_DB_PASSWORD is not set; the server will connect as the database owner " +
			"and switch roles with SET ROLE, which SQL in its sessions can undo. Set it (deploy/redeploy.sh generates one).")
		return
	}
	dsn := os.Getenv("RMM_DATABASE_URL")
	if dsn == "" {
		log.Error("RMM_DATABASE_URL is required")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := connectWithRetry(ctx, dsn)
	if err != nil {
		log.Error("provision-app-role: cannot connect", "error", err)
		os.Exit(1)
	}
	defer conn.Close(context.Background())
	if err := store.ProvisionAppRole(ctx, conn, role, password); err != nil {
		log.Error("provision-app-role failed", "role", role, "error", err)
		os.Exit(1)
	}
	log.Info("provision-app-role: application role can log in", "role", role)
}

// openAppStore opens the server's runtime pool as the restricted role and
// checks that row-level security binds it. Outside development (RMM_DEV
// unset) the server refuses to start when a login it was told is
// restricted turns out to be privileged.
func openAppStore(ctx context.Context, log *slog.Logger) *store.Store {
	role := envOr("RMM_APP_ROLE", "rmm_app")
	ownerDSN := os.Getenv("RMM_DATABASE_URL")
	appDSN := os.Getenv("RMM_APP_DATABASE_URL")
	password := os.Getenv("RMM_APP_DB_PASSWORD")

	var (
		st     *store.Store
		err    error
		legacy bool
	)
	switch {
	case appDSN != "":
		st, err = store.OpenAs(ctx, appDSN, "", "")
	case password != "":
		if ownerDSN == "" {
			log.Error("RMM_DATABASE_URL is required (host and database of the RMM_APP_ROLE login)")
			os.Exit(2)
		}
		st, err = store.OpenAs(ctx, ownerDSN, role, password)
	default:
		if ownerDSN == "" {
			log.Error("RMM_DATABASE_URL is required")
			os.Exit(2)
		}
		legacy = true
		st, err = store.Open(ctx, ownerDSN, role)
	}
	if err != nil {
		log.Error("database connection failed", "error", err)
		os.Exit(1)
	}
	if !legacy {
		// Nothing in the serving process needs the owner credentials;
		// keep them out of the environment of anything it starts.
		_ = os.Unsetenv("RMM_DATABASE_URL")
	}

	user, problems, err := st.RoleProblems(ctx)
	switch {
	case err != nil:
		log.Error("database role check failed", "error", err)
		if !devMode() {
			os.Exit(1)
		}
	case legacy:
		log.Warn("database: connected as the owner and switched to the app role with SET ROLE; "+
			"row-level security can be escaped with RESET ROLE. Set RMM_APP_DB_PASSWORD to log in as the app role directly.",
			"session_user", user, "role", role, "problems", strings.Join(problems, "; "))
	case len(problems) > 0:
		log.Error("database: the runtime login can bypass row-level security",
			"session_user", user, "problems", strings.Join(problems, "; "))
		if !devMode() {
			log.Error("refusing to start; use a restricted login (RMM_APP_DB_PASSWORD), or set RMM_DEV=true in development")
			os.Exit(1)
		}
	default:
		log.Info("database: running as restricted role", "session_user", user)
	}
	return st
}

func devMode() bool { return os.Getenv("RMM_DEV") == "true" }

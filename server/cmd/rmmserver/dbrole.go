package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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
//	                      you manage yourself (provision-app-role leaves the role
//	                      alone and only stores the context signing key derived
//	                      from its password; see migration 0047)
//
// With neither RMM_APP_DB_PASSWORD nor RMM_APP_DATABASE_URL the server
// falls back to the old behaviour, connecting as the owner and switching
// with SET ROLE, and warns: row-level security can then be escaped with
// RESET ROLE by any SQL that runs in its sessions.

// appDBPassword is the password the server logs in to the database with:
// RMM_APP_DB_PASSWORD, or the one inside RMM_APP_DATABASE_URL. The context
// signing key (store.DeriveContextKey) is derived from it. Empty in legacy
// mode, or when a self-managed DSN carries no password.
func appDBPassword() string {
	if appDSN := os.Getenv("RMM_APP_DATABASE_URL"); appDSN != "" {
		cfg, err := pgx.ParseConfig(appDSN)
		if err != nil {
			return ""
		}
		return cfg.Password
	}
	return os.Getenv("RMM_APP_DB_PASSWORD")
}

// runProvisionAppRole lets RMM_APP_ROLE log in with RMM_APP_DB_PASSWORD,
// strips it of privileges that bypass row-level security, and stores the
// database context signing key derived from the app password (migration
// 0047). Run by the container entrypoint after the migrations, on the
// owner connection. With RMM_APP_DATABASE_URL the login role is managed
// outside rmmagic; only the key is stored.
func runProvisionAppRole(log *slog.Logger) {
	role := envOr("RMM_APP_ROLE", "rmm_app")
	selfManaged := os.Getenv("RMM_APP_DATABASE_URL") != ""
	password := appDBPassword()
	if password == "" {
		if selfManaged {
			log.Warn("provision-app-role: RMM_APP_DATABASE_URL has no password, so no database context " +
				"signing key can be derived; tenant scope stays unsigned")
			return
		}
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
	if selfManaged {
		log.Info("provision-app-role: RMM_APP_DATABASE_URL is set; its login role is managed outside rmmagic")
	} else {
		if err := store.ProvisionAppRole(ctx, conn, role, password); err != nil {
			log.Error("provision-app-role failed", "role", role, "error", err)
			os.Exit(1)
		}
		log.Info("provision-app-role: application role can log in", "role", role)
	}
	if err := store.ProvisionContextKey(ctx, conn, store.DeriveContextKey(password)); err != nil {
		log.Error("provision-app-role: storing the database context key failed", "error", err)
		os.Exit(1)
	}
	log.Info("provision-app-role: database context signing key stored")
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
	// Sign the tenant scope and system lookups (migration 0047). Legacy
	// mode has no app password; it reads the provisioned key as the owner.
	if legacy {
		if conn, err := connectWithRetry(ctx, ownerDSN); err == nil {
			key, err := store.ReadContextKey(ctx, conn)
			_ = conn.Close(context.Background())
			if err != nil {
				log.Warn("database: could not read the context signing key", "error", err)
			}
			st.SetContextKey(key)
		}
	} else if pw := appDBPassword(); pw != "" {
		st.SetContextKey(store.DeriveContextKey(pw))
	}
	switch state, err := st.ContextState(ctx); {
	case err != nil:
		log.Error("database context check failed", "error", err)
		if !devMode() {
			os.Exit(1)
		}
	case state == "invalid":
		log.Error("database: the context signing key does not match the provisioned one, so every tenant " +
			"query would return nothing. The app password changed without `rmmserver provision-app-role` " +
			"being run on the owner connection; run it (the container entrypoint does).")
		if !devMode() {
			os.Exit(1)
		}
	case state == "off":
		log.Warn("database: no context signing key is provisioned, so SQL injected into a query could " +
			"switch tenants or call the auth lookups. Run `rmmserver provision-app-role` (the container entrypoint does).")
	default:
		log.Info("database: tenant scope and auth lookups are signed")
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

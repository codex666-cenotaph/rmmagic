// Package store wraps the Postgres pool and enforces the tenant-scoping
// contract: all tenant data access goes through WithTenant, which sets
// app.tenant_id with transaction-local scope so RLS applies. The server's
// connections log in as the restricted rmm_app role (OpenAs), making RLS
// the backstop even for buggy SQL.
package store

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	pool *pgxpool.Pool
	// ctxKey signs the database context WithTenant and System set
	// (context.go). nil: settings are sent unsigned, which the database
	// accepts only while no key is provisioned.
	ctxKey []byte
}

// Open connects the pool with the credentials in dsn. If appRole is
// non-empty every connection switches to it with SET ROLE after
// connecting, so the RLS policies (which target rmm_app) apply to its
// queries. That is the legacy runtime mode: the session user is still the
// owner, and any SQL in the session can RESET ROLE out of it. The server
// uses OpenAs instead; Open with an empty appRole is the privileged owner
// connection for bootstrap and tests.
func Open(ctx context.Context, dsn, appRole string) (*Store, error) {
	cfg, err := poolConfig(dsn)
	if err != nil {
		return nil, err
	}
	return open(ctx, cfg, appRole)
}

// OpenAs connects the pool to the database in dsn, but logs in as user
// with password instead of the credentials in dsn (host, port, database
// and TLS settings are kept). No SET ROLE is issued: the login role
// itself is the one RLS applies to. An empty user keeps the dsn's
// credentials.
func OpenAs(ctx context.Context, dsn, user, password string) (*Store, error) {
	cfg, err := poolConfig(dsn)
	if err != nil {
		return nil, err
	}
	if user != "" {
		cfg.ConnConfig.User = user
		cfg.ConnConfig.Password = password
	}
	return open(ctx, cfg, "")
}

// Every connection gets statement/lock timeouts so a blocked query (e.g.
// an interrupted migration holding an ACCESS EXCLUSIVE lock) fails fast
// with a 500 instead of hanging requests and draining the pool.
func poolConfig(dsn string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse dsn: %w", err)
	}
	if cfg.MaxConns < 10 {
		cfg.MaxConns = 10
	}
	if v := os.Getenv("RMM_DB_MAX_CONNS"); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("invalid RMM_DB_MAX_CONNS %q", v)
		}
		cfg.MaxConns = int32(n)
	}
	cfg.MaxConnLifetime = time.Hour
	cfg.MaxConnIdleTime = 30 * time.Minute
	return cfg, nil
}

func open(ctx context.Context, cfg *pgxpool.Config, appRole string) (*Store, error) {
	setup := "SET lock_timeout = '3s'; " +
		"SET statement_timeout = '15s'; " +
		"SET idle_in_transaction_session_timeout = '15s'"
	if appRole != "" {
		setup += "; SET ROLE " + pgx.Identifier{appRole}.Sanitize()
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, setup)
		return err
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close() { s.pool.Close() }

// WithTenant runs fn inside a transaction scoped to tenantID. The
// setting is transaction-local (set_config(..., true)), never
// session-level: connections are pooled and must not leak tenant state.
func (s *Store) WithTenant(ctx context.Context, tenantID uuid.UUID, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := SetTenantContext(ctx, tx, s.ctxKey, tenantID); err != nil {
			return fmt.Errorf("set tenant: %w", err)
		}
		return fn(tx)
	})
}

// System runs fn without a tenant scope. Only the SECURITY DEFINER
// auth_lookup_* functions return rows in this mode; everything else
// fails closed under RLS.
//
// The transaction carries the signed system marker the auth_lookup_*
// functions require (migration 0047), so they answer only here, never to
// SQL running inside a tenant transaction.
func (s *Store) System(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if s.ctxKey != nil {
			if _, err := tx.Exec(ctx, "SELECT set_config('app.system_sig', $1, true)",
				SignContext(s.ctxKey, "system", "")); err != nil {
				return fmt.Errorf("set system context: %w", err)
			}
		}
		return fn(tx)
	})
}

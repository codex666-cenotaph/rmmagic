package store

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Signed database context (migration 0047, security finding RMM-18).
//
// app.tenant_id selects the tenant row-level security lets a transaction
// see, and SQL can set it. So the server also sets app.tenant_sig, an
// HMAC of the tenant ID under a key the restricted role cannot read, and
// current_tenant_id() ignores an unsigned or mis-signed tenant. Likewise
// System transactions carry app.system_sig, without which the
// auth_lookup_* functions (password hashes, sessions, tokens) return
// nothing. SQL injected into a query can then neither switch tenants nor
// read those secrets: it cannot compute a signature.
//
// The key is derived from the app role's password, which the server has
// to know anyway, and stored in db_context_key (owner-only) by
// `rmmserver provision-app-role`.

const contextKeyLabel = "rmmagic db-context key v1"

// DeriveContextKey derives the context signing key from the app role's
// database password.
func DeriveContextKey(appPassword string) []byte {
	m := hmac.New(sha256.New, []byte(appPassword))
	m.Write([]byte(contextKeyLabel))
	return m.Sum(nil)
}

// SignContext is the signature the database expects for kind:val,
// hex(HMAC-SHA256(key, kind + ":" + val)); see db_context_ok.
func SignContext(key []byte, kind, val string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(kind + ":" + val))
	return hex.EncodeToString(m.Sum(nil))
}

// SetContextKey makes the store sign the context of every transaction it
// starts. Call it before the store is used.
func (s *Store) SetContextKey(key []byte) { s.ctxKey = key }

// SetTenantContext scopes tx to tenantID: app.tenant_id, plus its
// signature when key is set. Transaction-local, never session-level.
func SetTenantContext(ctx context.Context, tx pgx.Tx, key []byte, tenantID uuid.UUID) error {
	id := tenantID.String()
	if key == nil {
		_, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", id)
		return err
	}
	_, err := tx.Exec(ctx,
		"SELECT set_config('app.tenant_id', $1, true), set_config('app.tenant_sig', $2, true)",
		id, SignContext(key, "tenant", id))
	return err
}

// ProvisionContextKey stores key as the database's context signing key.
// Owner (migration) connection only; idempotent.
func ProvisionContextKey(ctx context.Context, q Querier, key []byte) error {
	if len(key) != sha256.Size {
		return fmt.Errorf("context key must be %d bytes", sha256.Size)
	}
	_, err := q.Exec(ctx, `
		INSERT INTO db_context_key (id, key) VALUES (true, $1)
		ON CONFLICT (id) DO UPDATE SET key = EXCLUDED.key, updated_at = now()
		WHERE db_context_key.key IS DISTINCT FROM EXCLUDED.key`, key)
	return err
}

// ReadContextKey returns the provisioned key, or nil when none is.
// Owner connection only (the app role cannot read it).
func ReadContextKey(ctx context.Context, q Querier) ([]byte, error) {
	var key []byte
	err := q.QueryRow(ctx, "SELECT key FROM db_context_key WHERE id").Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return key, err
}

// ContextState reports, from the database's side, whether this store's
// signatures are accepted: "off" (no key provisioned, nothing checked),
// "valid", or "invalid" (the store signs with a different key than the
// one provisioned, e.g. the app password changed without provision-app-role
// being run: every tenant query would see nothing).
func (s *Store) ContextState(ctx context.Context) (string, error) {
	var state string
	err := s.System(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT db_context_state()").Scan(&state)
	})
	return state, err
}

// ContextKey returns the key the store signs with (nil: unsigned).
func (s *Store) ContextKey() []byte { return s.ctxKey }

// LoadContextKey reads the provisioned key and signs with it from now on.
// Only an owner connection can read it (bootstrap, legacy SET ROLE mode).
func (s *Store) LoadContextKey(ctx context.Context) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	key, err := ReadContextKey(ctx, conn)
	if err != nil {
		return err
	}
	s.ctxKey = key
	return nil
}

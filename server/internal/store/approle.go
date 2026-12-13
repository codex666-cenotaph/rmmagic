package store

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The server's runtime connection logs in directly as the restricted
// application role (rmm_app), so the session user itself is subject to
// row-level security. Connecting as the schema owner and switching with
// SET ROLE is weaker: any SQL that runs in such a session can RESET ROLE
// and become the owner (a superuser in the Docker image), bypassing every
// policy.

// Querier is the subset of pgx used by the role helpers; *pgx.Conn,
// pgx.Tx and *pgxpool.Pool all satisfy it.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// MinAppPasswordLen is the shortest application-role password accepted.
const MinAppPasswordLen = 16

// ProvisionAppRole lets role log in with password, and makes sure it is
// not privileged: no superuser, CREATEDB, CREATEROLE, REPLICATION or
// BYPASSRLS. It must run on an owner (migration) connection after the
// migrations have created the role, and is idempotent: run it on every
// deploy. Afterwards it checks that role cannot become a privileged role
// or the schema owner through role membership, and fails if it can.
//
// The password is sent as a SCRAM-SHA-256 verifier computed here, never
// in clear text, so it cannot end up in the Postgres statement log.
func ProvisionAppRole(ctx context.Context, q Querier, role, password string) error {
	if role == "" {
		return errors.New("app role name is empty")
	}
	if len(password) < MinAppPasswordLen {
		return fmt.Errorf("app role password must be at least %d characters", MinAppPasswordLen)
	}
	verifier, err := scramVerifier(password)
	if err != nil {
		return err
	}

	var exists, isSelf bool
	if err := q.QueryRow(ctx,
		`SELECT EXISTS (SELECT FROM pg_roles WHERE rolname = $1), $1 = current_user`,
		role).Scan(&exists, &isSelf); err != nil {
		return fmt.Errorf("look up role %s: %w", role, err)
	}
	if !exists {
		return fmt.Errorf("role %s does not exist: run the migrations first", role)
	}
	if isSelf {
		return fmt.Errorf("refusing to provision %s: it is the role this connection (the owner) uses", role)
	}

	var stmt string
	if err := q.QueryRow(ctx, `SELECT format(
		'ALTER ROLE %I WITH LOGIN INHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD %L',
		$1::text, $2::text)`, role, verifier).Scan(&stmt); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, stmt); err != nil {
		return fmt.Errorf("alter role %s: %w", role, err)
	}

	problems, err := roleProblems(ctx, q, role)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("role %s is still privileged: %s", role, strings.Join(problems, "; "))
	}
	return nil
}

// RoleProblems reports why the session user of this pool's connections
// could escape row-level security: it is a superuser, has BYPASSRLS, owns
// (or can become the owner of) the schema's tables, or can SET ROLE to a
// role that is privileged. An empty result means RLS binds it.
func (s *Store) RoleProblems(ctx context.Context) (sessionUser string, problems []string, err error) {
	if err := s.pool.QueryRow(ctx, `SELECT session_user::text`).Scan(&sessionUser); err != nil {
		return "", nil, err
	}
	problems, err = roleProblems(ctx, s.pool, sessionUser)
	return sessionUser, problems, err
}

func roleProblems(ctx context.Context, q Querier, role string) ([]string, error) {
	var super, bypass, owner bool
	var privileged []string
	err := q.QueryRow(ctx, `
		SELECT r.rolsuper,
		       r.rolbypassrls,
		       EXISTS (SELECT FROM pg_class c
		                WHERE c.relnamespace = 'public'::regnamespace
		                  AND c.relkind IN ('r', 'p')
		                  AND pg_has_role(r.oid, c.relowner, 'MEMBER')),
		       coalesce(array(SELECT p.rolname::text FROM pg_roles p
		                       WHERE p.oid <> r.oid
		                         AND (p.rolsuper OR p.rolbypassrls)
		                         AND pg_has_role(r.oid, p.oid, 'MEMBER')
		                       ORDER BY 1), '{}')
		  FROM pg_roles r
		 WHERE r.rolname = $1`, role).Scan(&super, &bypass, &owner, &privileged)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("role %s does not exist", role)
	}
	if err != nil {
		return nil, fmt.Errorf("check role %s: %w", role, err)
	}
	var problems []string
	if super {
		problems = append(problems, "is a superuser")
	}
	if bypass {
		problems = append(problems, "has BYPASSRLS")
	}
	if owner {
		problems = append(problems, "owns tables in schema public (or is a member of their owner)")
	}
	if len(privileged) > 0 && !super {
		problems = append(problems, "is a member of privileged role(s) "+strings.Join(privileged, ", "))
	}
	return problems, nil
}

// scramVerifier returns the SCRAM-SHA-256 verifier Postgres stores for
// password (RFC 5802/7677, as produced by libpq's PQencryptPasswordConn).
// Only printable ASCII passwords are accepted: for those SASLprep is the
// identity, so the verifier matches what the server computes at login.
func scramVerifier(password string) (string, error) {
	for _, c := range []byte(password) {
		if c < 0x21 || c > 0x7e {
			return "", errors.New("app role password must be printable ASCII without spaces")
		}
	}
	const iterations = 4096
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return "", err
	}
	mac := func(key []byte, msg string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(msg))
		return h.Sum(nil)
	}
	stored := sha256.Sum256(mac(salted, "Client Key"))
	server := mac(salted, "Server Key")
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s",
		iterations, b64(salt), b64(stored[:]), b64(server)), nil
}

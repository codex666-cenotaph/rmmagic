package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

// runFixMigrationHistory repairs the golang-migrate version of databases
// that ran the CloudManager migration/backup branch before it was merged.
//
// On that branch its schema changes were numbered 0018-0020, while main
// used 0018-0022 for other changes (AI clearance, assistant history, ...);
// after the merge they are 0023-0025. golang-migrate only records the
// highest version, so such a database (at 18-20, with the cloud tables but
// without main's 0018) would skip main's 0018-0020 and re-run the cloud
// ones. Rewinding it to 17 makes 'migrate up' apply main's 0018-0022 and
// then 0023-0025, which are written to be re-runnable.
//
// Runs before 'migrate up' in docker-entrypoint.sh; a no-op for every
// other database (new, main-only, or already repaired).
func runFixMigrationHistory(log *slog.Logger) {
	dsn := os.Getenv("RMM_DATABASE_URL")
	if dsn == "" {
		log.Error("RMM_DATABASE_URL is required")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := connectWithRetry(ctx, dsn)
	if err != nil {
		log.Error("fix-migration-history: cannot connect", "error", err)
		os.Exit(1)
	}
	defer conn.Close(context.Background())

	fixed, version, err := fixMigrationHistory(ctx, conn)
	if err != nil {
		log.Error("fix-migration-history failed", "error", err)
		os.Exit(1)
	}
	if fixed {
		log.Warn("migration history rewound to 17: this database ran the CloudManager branch's old migration numbering",
			"was_version", version)
	}
}

func connectWithRetry(ctx context.Context, dsn string) (*pgx.Conn, error) {
	for {
		conn, err := pgx.Connect(ctx, dsn)
		if err == nil {
			return conn, nil
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(2 * time.Second):
		}
	}
}

// fixMigrationHistory rewinds the recorded version when the database
// carries the old branch numbering. Returns whether it did and the version
// it found.
func fixMigrationHistory(ctx context.Context, conn *pgx.Conn) (bool, int64, error) {
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('public.schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return false, 0, err
	}
	if !exists {
		return false, 0, nil // fresh database
	}
	var version int64
	var dirty bool
	err := conn.QueryRow(ctx, `SELECT version, dirty FROM schema_migrations LIMIT 1`).Scan(&version, &dirty)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	if version < 18 || version > 20 {
		return false, version, nil
	}
	// The old branch's 0018 created cloud_migrations; main's 0018 adds
	// scripts.ai_cleared. Old numbering = the first without the second.
	var cloudTables, aiCleared bool
	if err := conn.QueryRow(ctx, `
		SELECT to_regclass('public.cloud_migrations') IS NOT NULL,
		       EXISTS (SELECT 1 FROM information_schema.columns
		               WHERE table_schema = 'public' AND table_name = 'scripts' AND column_name = 'ai_cleared')`).
		Scan(&cloudTables, &aiCleared); err != nil {
		return false, version, err
	}
	if !cloudTables || aiCleared {
		return false, version, nil
	}
	if _, err := conn.Exec(ctx, `UPDATE schema_migrations SET version = 17, dirty = false`); err != nil {
		return false, version, err
	}
	return true, version, nil
}

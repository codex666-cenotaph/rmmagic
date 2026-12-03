package api

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
)

// testLogRetentionFlow covers the log retention setting and the worker's
// pruning: only finished jobs past the window go (with their output and
// applied CloudManager task records); queued jobs, unapplied cloud tasks,
// recent jobs and other tenants' history stay.
func testLogRetentionFlow(t *testing.T, alpha, beta *client, appStore, priv *store.Store) {
	t.Helper()
	ctx := context.Background()

	// --- settings ---
	if d := alpha.get(t, "/api/v1/settings/log-retention", 200)["job_log_days"]; d != float64(0) {
		t.Fatalf("default job_log_days = %v, want 0 (keep everything)", d)
	}
	alpha.req(t, "PUT", "/api/v1/settings/log-retention", obj{"job_log_days": 3}, 400)
	alpha.req(t, "PUT", "/api/v1/settings/log-retention", obj{"job_log_days": 5000}, 400)
	alpha.req(t, "PUT", "/api/v1/settings/log-retention", obj{}, 400)
	alpha.req(t, "PUT", "/api/v1/settings/log-retention", obj{"job_log_days": 30}, 200)
	if d := alpha.get(t, "/api/v1/settings/log-retention", 200)["job_log_days"]; d != float64(30) {
		t.Fatalf("saved job_log_days = %v", d)
	}
	if d := beta.get(t, "/api/v1/settings/log-retention", 200)["job_log_days"]; d != float64(0) {
		t.Fatalf("retention leaked across tenants: beta has %v", d)
	}

	// --- pruning ---
	// Age every job of both tenants by 60 days, then make one finished
	// alpha job recent again so it must survive.
	ids := func(q string, args ...any) map[string]bool {
		out := map[string]bool{}
		if err := priv.System(ctx, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, q, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					return err
				}
				out[id] = true
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	const finished = `j.status IN ('succeeded','failed','timed_out','expired')`
	const unapplied = `EXISTS (SELECT 1 FROM cloud_tasks ct WHERE ct.job_id = j.id AND ct.applied_at IS NULL)`
	var recentID string
	if err := priv.System(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE jobs SET created_at = created_at - interval '60 days',
			finished_at = finished_at - interval '60 days'`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			UPDATE jobs SET created_at = now() - interval '1 day', finished_at = now() - interval '1 day'
			WHERE id = (SELECT j.id FROM jobs j JOIN tenants te ON te.id = j.tenant_id
			            WHERE te.slug = 'alpha' AND `+finished+`
			              AND NOT EXISTS (SELECT 1 FROM cloud_tasks ct WHERE ct.job_id = j.id)
			            ORDER BY j.created_at LIMIT 1)
			RETURNING id::text`).Scan(&recentID)
	}); err != nil {
		t.Fatal(err)
	}
	alphaJobs := `SELECT j.id::text FROM jobs j JOIN tenants te ON te.id = j.tenant_id WHERE te.slug = 'alpha'`
	mustGo := ids(alphaJobs+` AND `+finished+` AND j.id::text <> $1 AND NOT `+unapplied, recentID)
	mustStay := ids(alphaJobs + ` AND (NOT ` + finished + ` OR ` + unapplied + `)`)
	mustStay[recentID] = true
	betaBefore := ids(`SELECT j.id::text FROM jobs j JOIN tenants te ON te.id = j.tenant_id WHERE te.slug = 'beta'`)
	if len(mustGo) == 0 {
		t.Fatal("test needs old finished alpha jobs to prune")
	}

	worker.New(appStore, slog.New(slog.NewTextHandler(io.Discard, nil)), nil).Tick(ctx)

	all := ids(`SELECT id::text FROM jobs`)
	for id := range mustGo {
		if all[id] {
			t.Fatalf("old finished job %s was not pruned", id)
		}
	}
	for id := range mustStay {
		if !all[id] {
			t.Fatalf("job %s must stay (queued, running, unapplied cloud task or recent) but was pruned", id)
		}
	}
	for id := range betaBefore {
		if !all[id] {
			t.Fatalf("beta keeps everything (no retention set), but job %s was pruned", id)
		}
	}
	if orphans := ids(`SELECT o.job_id::text FROM job_outputs o LEFT JOIN jobs j ON j.id = o.job_id WHERE j.id IS NULL`); len(orphans) > 0 {
		t.Fatalf("job output outlived its job: %v", orphans)
	}
	alpha.get(t, "/api/v1/jobs/"+recentID, 200)
	for id := range mustGo {
		alpha.req(t, "GET", "/api/v1/jobs/"+id, nil, 404)
		break
	}

	// Back to keep-everything for any flow that runs later.
	alpha.req(t, "PUT", "/api/v1/settings/log-retention", obj{"job_log_days": 0}, 200)
}

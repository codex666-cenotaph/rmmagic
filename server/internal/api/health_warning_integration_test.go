package api

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// TestHealthCheckWarningJobSucceeds checks that a health check reporting a
// warning leaves a succeeded job and a device in the warning state, while
// critical results, checks that never completed and ordinary scripts keep
// the job status the agent reported.
func TestHealthCheckWarningJobSucceeds(t *testing.T) {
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
	tenantID, err := bootstrap.Run(ctx, priv, bootstrap.Input{
		TenantName: "MSP Alpha", Slug: "alpha", Email: "owner@alpha.test", Password: "alpha-owner-pass-1"})
	if err != nil {
		t.Fatal(err)
	}

	var deviceID, scriptID uuid.UUID
	sys := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := priv.System(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	sys(func(tx pgx.Tx) error {
		var customerID, siteID uuid.UUID
		if err := tx.QueryRow(ctx, `INSERT INTO customers (tenant_id, name) VALUES ($1, 'Acme') RETURNING id`,
			tenantID).Scan(&customerID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO sites (tenant_id, customer_id, name) VALUES ($1, $2, 'HQ') RETURNING id`,
			tenantID, customerID).Scan(&siteID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO devices (tenant_id, site_id, hostname, os, arch) VALUES ($1, $2, 'web-01', 'linux', 'amd64') RETURNING id`,
			tenantID, siteID).Scan(&deviceID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO scripts (tenant_id, name, language, body) VALUES ($1, 'disk check', 'bash', 'exit 1') RETURNING id`,
			tenantID).Scan(&scriptID)
	})

	// newJob creates a schedule of the given check type and one sent job
	// from it, returning the job's command id.
	newJob := func(name, checkType string) string {
		t.Helper()
		var cmd string
		sys(func(tx pgx.Tx) error {
			var schedID uuid.UUID
			if err := tx.QueryRow(ctx, `
				INSERT INTO schedules (tenant_id, script_id, name, cron, target, next_run_at, check_type, warning_exit_codes)
				VALUES ($1, $2, $3, '*/5 * * * *', '{}', now(), $4, '{1}') RETURNING id`,
				tenantID, scriptID, name, checkType).Scan(&schedID); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `
				INSERT INTO jobs (tenant_id, script_id, device_id, status, script_body, language, schedule_id, sent_at)
				VALUES ($1, $2, $3, 'sent', 'exit 1', 'bash', $4, now()) RETURNING command_id`,
				tenantID, scriptID, deviceID, schedID).Scan(&cmd)
		})
		return cmd
	}
	// complete delivers an agent result the way the gateway does.
	complete := func(cmd, status string, exitCode *int, output string) {
		t.Helper()
		sys(func(tx pgx.Tx) error {
			now := time.Now()
			if err := store.CompleteJob(ctx, tx, cmd, status, output, exitCode, now, now); err != nil {
				return err
			}
			return store.RecordJobHealth(ctx, tx, cmd, exitCode, output)
		})
	}
	// check returns the job's status and the device health for its check.
	check := func(cmd string) (jobStatus, health string) {
		t.Helper()
		sys(func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				SELECT j.status, COALESCE(dh.status, '')
				FROM jobs j
				LEFT JOIN device_health dh ON dh.device_id = j.device_id AND dh.schedule_id = j.schedule_id
				WHERE j.command_id = $1`, cmd).Scan(&jobStatus, &health)
		})
		return
	}
	code := func(n int) *int { return &n }

	cases := []struct {
		name, checkType, agentStatus string
		exitCode                     *int
		output                       string
		wantJob, wantHealth          string
	}{
		{"warning exit code", "exit_code", "failed", code(1), "disk 85% full", "succeeded", "warning"},
		{"critical exit code", "exit_code", "failed", code(2), "disk 99% full", "failed", "critical"},
		{"healthy", "exit_code", "succeeded", code(0), "", "succeeded", "healthy"},
		{"warning output, non-zero exit", "output", "failed", code(3), "HEALTH=warning", "succeeded", "warning"},
		{"critical output", "output", "failed", code(1), "HEALTH=critical", "failed", "critical"},
		{"timed out", "exit_code", "timed_out", nil, "", "timed_out", "critical"},
		{"plain schedule", "none", "failed", code(1), "", "failed", ""},
	}
	for _, c := range cases {
		cmd := newJob(c.name, c.checkType)
		complete(cmd, c.agentStatus, c.exitCode, c.output)
		job, health := check(cmd)
		if job != c.wantJob || health != c.wantHealth {
			t.Errorf("%s: job %q, health %q; want job %q, health %q", c.name, job, health, c.wantJob, c.wantHealth)
		}
	}

	// A duplicate delivery of the warning result changes nothing.
	cmd := newJob("duplicate", "exit_code")
	complete(cmd, "failed", code(1), "")
	complete(cmd, "failed", code(1), "")
	if job, health := check(cmd); job != "succeeded" || health != "warning" {
		t.Errorf("duplicate delivery: job %q, health %q", job, health)
	}
}

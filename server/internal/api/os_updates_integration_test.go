package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/osupdate"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
)

// TestOSUpdatesIntegration drives the OS update feature end to end against
// a real database: manual scans, the agent's result becoming the device's
// OS status (build, latest version, pending updates), the fleet view, a
// manual install with reboot, periodic rescans, and a maintenance-window
// policy firing once per window through the worker.
func TestOSUpdatesIntegration(t *testing.T) {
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
	if _, err := bootstrap.Run(ctx, priv, bootstrap.Input{
		TenantName: "MSP Alpha", Slug: "alpha", Email: "owner@alpha.test", Password: "alpha-owner-pass-1"}); err != nil {
		t.Fatal(err)
	}
	appStore, err := openAppStore(ctx, dsn, priv)
	if err != nil {
		t.Fatal(err)
	}
	defer appStore.Close()
	box, _ := secrets.NewBox(strings.Repeat("0badc0de", 8))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(appStore, box, log, false)
	wk := worker.New(appStore, log, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	c := newClient(t, ts.URL)
	c.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	cust := c.post(t, "/api/v1/customers", obj{"name": "Acme"}, 201)
	site := c.post(t, "/api/v1/customers/"+cust["id"].(string)+"/sites", obj{"name": "HQ"}, 201)
	tok := c.post(t, "/api/v1/enrollment-tokens", obj{"site_id": site["id"], "max_uses": 10}, 201)
	enroll := func(host, goos string) string {
		pk := newTestKey(t).Public()
		res := newClient(t, ts.URL).post(t, "/agent/v1/enroll", obj{
			"token": tok["token"], "hostname": host, "os": goos, "arch": "amd64",
			"agent_version": "1.0.0", "pubkey": hybridsig.EncodePublicKeyText(pk),
		}, 201)
		return res["device_id"].(string)
	}
	lin := enroll("lin", "linux")
	win := enroll("win", "windows")
	mac := enroll("mac", "darwin")
	bsd := enroll("bsd", "freebsd")

	var tenantID uuid.UUID
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT tenant_id FROM devices WHERE id=$1`, lin).Scan(&tenantID)
	})

	// --- manual scan -------------------------------------------------------
	c.post(t, "/api/v1/os-updates/scan", obj{"device_ids": []string{}}, 400)
	res := c.post(t, "/api/v1/os-updates/scan", obj{"device_ids": []string{lin, win, mac, bsd}}, 201)
	if res["queued"].(float64) != 3 {
		t.Fatalf("scan queued: %v", res)
	}
	skipped := map[string]string{}
	jobIDs := map[string]string{}
	for _, r := range res["results"].([]any) {
		m := r.(map[string]any)
		if s, ok := m["skipped"].(string); ok {
			skipped[m["hostname"].(string)] = s
		} else {
			jobIDs[m["hostname"].(string)] = m["job_id"].(string)
		}
	}
	if !strings.Contains(skipped["bsd"], "freebsd") {
		t.Fatalf("bsd should be skipped: %v", skipped)
	}
	// A second scan while the first is queued is skipped, not doubled.
	if again := c.post(t, "/api/v1/os-updates/scan", obj{"device_ids": []string{lin}}, 201); again["queued"].(float64) != 0 {
		t.Fatalf("duplicate scan queued: %v", again)
	}

	// The jobs are built-in script jobs with the platform's script.
	var kind, lang string
	var params json.RawMessage
	var scriptID *uuid.UUID
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT kind, script_id, language, parameters FROM jobs WHERE id=$1`,
			jobIDs["win"]).Scan(&kind, &scriptID, &lang, &params)
	})
	if kind != "os_update" || scriptID != nil || lang != "batch" || osupdate.ParseParams(params).Action != "scan" {
		t.Fatalf("win job: kind=%s script=%v lang=%s params=%s", kind, scriptID, lang, params)
	}

	// complete finishes a job the way the gateway does when the agent's
	// result arrives.
	complete := func(jobID, status, output string, exit int) {
		t.Helper()
		err := appStore.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
			var cmd string
			if err := tx.QueryRow(ctx, `SELECT command_id FROM jobs WHERE id=$1`, jobID).Scan(&cmd); err != nil {
				return err
			}
			now := time.Now()
			if err := store.CompleteJob(ctx, tx, cmd, status, output, &exit, now, now); err != nil {
				return err
			}
			return osupdate.ApplyResult(ctx, tx, cmd)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	complete(jobIDs["lin"], "succeeded", strings.Join([]string{
		"OSU os_name=Ubuntu", "OSU os_version=22.04.4 LTS", "OSU os_build=5.15.0-105-generic",
		"OSU class=server", "OSU scan_begin=1", "OSU source=apt",
		"OSU update=libc6\tlibc6 2.35-0ubuntu3.7\t2.35-0ubuntu3.7\t2.35-0ubuntu3.6\t1\tsecurity\t1",
		"OSU update=curl\tcurl 8.5\t8.5\t8.4\t0\tupdate\t0",
		"OSU latest_version=24.04.1 LTS", "OSU upgrade_available=1",
		"OSU pending=2", "OSU security=1", "OSU reboot_required=0",
	}, "\n"), 0)
	complete(jobIDs["win"], "succeeded", strings.Join([]string{
		"OSU os_name=Windows 11 Pro", "OSU os_version=23H2", "OSU os_build=22631.4602",
		"OSU class=workstation", "OSU source=wua", "OSU scan_begin=1",
		"OSU upgrade_available=0", "OSU pending=0", "OSU security=0", "OSU reboot_required=0",
	}, "\n"), 0)
	complete(jobIDs["mac"], "failed", "OSU os_name=macOS\nOSU os_version=14.5\nOSU os_build=23F79\nOSU error=softwareupdate failed\n", 1)

	fleet := c.get(t, "/api/v1/os-updates", 200)
	byHost := map[string]map[string]any{}
	for _, d := range fleet["devices"].([]any) {
		m := d.(map[string]any)
		byHost[m["hostname"].(string)] = m
	}
	l := byHost["lin"]
	if l["os_build"] != "5.15.0-105-generic" || l["latest_version"] != "24.04.1 LTS" ||
		l["pending_count"].(float64) != 2 || l["state"] != "security_updates" || l["class"] != "server" {
		t.Fatalf("lin: %v", l)
	}
	if w := byHost["win"]; w["state"] != "up_to_date" || w["os_build"] != "22631.4602" {
		t.Fatalf("win: %v", w)
	}
	if m := byHost["mac"]; m["state"] != "error" || m["os_build"] != "23F79" || m["error"] != "softwareupdate failed" {
		t.Fatalf("mac: %v", m)
	}
	if b := byHost["bsd"]; b["state"] != "unsupported" {
		t.Fatalf("bsd: %v", b)
	}
	if s := fleet["summary"].(map[string]any); s["devices"].(float64) != 4 || s["upgrade_available"].(float64) != 1 {
		t.Fatalf("summary: %v", s)
	}

	dev := c.get(t, "/api/v1/devices/"+lin+"/os-updates", 200)
	if ups := dev["updates"].([]any); len(ups) != 2 || ups[0].(map[string]any)["security"] != true {
		t.Fatalf("device updates: %v", dev["updates"])
	}
	if len(dev["jobs"].([]any)) != 1 {
		t.Fatalf("device jobs: %v", dev["jobs"])
	}

	// --- manual install ----------------------------------------------------
	c.post(t, "/api/v1/os-updates/install", obj{"device_ids": []string{lin}, "reboot": "maybe"}, 400)
	inst := c.post(t, "/api/v1/os-updates/install", obj{
		"device_ids": []string{lin}, "include": "security", "reboot": "if_required"}, 201)
	instJob := inst["results"].([]any)[0].(map[string]any)["job_id"].(string)
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT parameters FROM jobs WHERE id=$1`, instJob).Scan(&params)
	})
	if p := osupdate.ParseParams(params); p.Action != "install" || p.Include != "security" || p.Reboot != "if_required" || p.AllowUpgrade {
		t.Fatalf("install params: %+v", p)
	}
	complete(instJob, "succeeded", strings.Join([]string{
		"OSU os_name=Ubuntu", "OSU os_version=22.04.4 LTS", "OSU os_build=5.15.0-105-generic",
		"OSU class=server", "OSU scan_begin=1", "OSU pending=1", "OSU security=0",
		"OSU update=curl\tcurl 8.5\t8.5\t8.4\t0\tupdate\t0",
		"OSU reboot_required=1", "OSU installed=1", "OSU install_status=ok", "OSU rebooting=1",
	}, "\n"), 0)
	l = c.get(t, "/api/v1/devices/"+lin+"/os-updates", 200)["status"].(map[string]any)
	if l["last_install_status"] != "rebooting" || l["last_install_count"].(float64) != 1 ||
		l["pending_count"].(float64) != 1 || l["reboot_required"] != true {
		t.Fatalf("after install: %v", l)
	}
	var rescanAt *time.Time
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT rescan_at FROM device_os_status WHERE device_id=$1`, lin).Scan(&rescanAt)
	})
	if rescanAt == nil || time.Until(*rescanAt) < 10*time.Minute {
		t.Fatalf("rescan after reboot: %v", rescanAt)
	}

	// --- periodic scans --------------------------------------------------------
	// Devices seen recently without a fresh scan get one from the worker;
	// lin is due again once its post-reboot rescan time passes.
	lin2 := enroll("lin2", "linux")
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE devices SET last_seen_at = now()`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE device_os_status SET rescan_at = now() - interval '1 minute' WHERE device_id=$1`, lin)
		return err
	})
	wk.Tick(ctx)
	scanned := map[string]bool{}
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT device_id::text FROM jobs WHERE kind='os_update'
			AND parameters->>'ACTION'='scan' AND status='pending'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			_ = rows.Scan(&id)
			scanned[id] = true
		}
		return rows.Err()
	})
	if !scanned[lin2] || !scanned[lin] || scanned[win] || scanned[bsd] {
		t.Fatalf("periodic scans: %v (lin=%s lin2=%s)", scanned, lin, lin2)
	}

	// --- restart ---------------------------------------------------------------
	// Only connected devices are restarted (mac is offline), never one that
	// is installing updates, and a second request while one is queued is
	// skipped.
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE devices SET last_seen_at = now() - interval '1 hour' WHERE id=$1`, mac)
		return err
	})
	rb := c.post(t, "/api/v1/os-updates/reboot", obj{"device_ids": []string{lin, mac, bsd}}, 201)
	if rb["queued"].(float64) != 1 {
		t.Fatalf("reboot queued: %v", rb)
	}
	var rebootJob string
	for _, r := range rb["results"].([]any) {
		m := r.(map[string]any)
		switch m["hostname"] {
		case "lin":
			rebootJob, _ = m["job_id"].(string)
		case "mac":
			if m["skipped"] != "the device is offline" {
				t.Fatalf("mac reboot: %v", m)
			}
		case "bsd":
			if !strings.Contains(m["skipped"].(string), "freebsd") {
				t.Fatalf("bsd reboot: %v", m)
			}
		}
	}
	if again := c.post(t, "/api/v1/os-updates/reboot", obj{"device_ids": []string{lin}}, 201); again["queued"].(float64) != 0 {
		t.Fatalf("duplicate reboot queued: %v", again)
	}
	var rbParams json.RawMessage
	var rbExpires time.Time
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT parameters, expires_at FROM jobs WHERE id=$1`, rebootJob).Scan(&rbParams, &rbExpires)
	})
	if osupdate.ParseParams(rbParams).Action != "reboot" || time.Until(rbExpires) > 15*time.Minute {
		t.Fatalf("reboot job: params=%s expires=%v", rbParams, rbExpires)
	}
	if st := c.get(t, "/api/v1/devices/"+lin+"/os-updates", 200)["status"].(map[string]any); st["reboot_in_flight"] != true {
		t.Fatalf("reboot in flight: %v", st)
	}
	winInst := c.post(t, "/api/v1/os-updates/install", obj{"device_ids": []string{win}}, 201)
	if r := c.post(t, "/api/v1/os-updates/reboot", obj{"device_ids": []string{win}}, 201); r["queued"].(float64) != 0 ||
		!strings.Contains(r["results"].([]any)[0].(map[string]any)["skipped"].(string), "being installed") {
		t.Fatalf("reboot during install: %v", r)
	}
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE jobs SET status='expired' WHERE id=$1`,
			winInst["results"].([]any)[0].(map[string]any)["job_id"])
		return err
	})
	complete(rebootJob, "succeeded", "OSU os_name=Ubuntu\nrestarting in 1 minute\nOSU rebooting=1\n", 0)
	l = c.get(t, "/api/v1/devices/"+lin+"/os-updates", 200)["status"].(map[string]any)
	if l["reboot_required"] != false || l["last_reboot_at"] == nil || l["reboot_in_flight"] != false ||
		l["os_build"] != "5.15.0-105-generic" || l["pending_count"].(float64) != 1 {
		t.Fatalf("after reboot: %v", l)
	}
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT rescan_at FROM device_os_status WHERE device_id=$1`, lin).Scan(&rescanAt)
	})
	if rescanAt == nil || time.Until(*rescanAt) < 10*time.Minute {
		t.Fatalf("rescan after restart: %v", rescanAt)
	}
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE devices SET last_seen_at = now()`)
		return err
	})

	// --- policies ----------------------------------------------------------------
	c.post(t, "/api/v1/os-update-policies", obj{"name": "bad", "scope_type": "tenant",
		"schedule_kind": "maintenance_window", "start_time": "22:00"}, 400)
	nowUTC := time.Now().UTC().Add(-10 * time.Minute)
	pol := c.post(t, "/api/v1/os-update-policies", obj{
		"name": "Servers weekly", "enabled": true, "scope_type": "tenant", "device_class": "server",
		"schedule_kind": "maintenance_window", "days_of_week": []int{0, 1, 2, 3, 4, 5, 6},
		"start_time": nowUTC.Format("15:04"), "duration_minutes": 60, "timezone": "UTC",
		"include": "all", "reboot": "if_required",
	}, 201)
	polID := pol["id"].(string)
	got := c.get(t, "/api/v1/os-update-policies/"+polID, 200)
	if got["window_open"] != true || got["next_window_at"] == nil {
		t.Fatalf("policy: %v", got)
	}

	// Finish lin's pending scan first (an install would be queued anyway).
	wk.Tick(ctx)
	policyJobs := func() map[string]time.Time {
		out := map[string]time.Time{}
		_ = priv.System(ctx, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT device_id::text, expires_at FROM jobs
				WHERE os_update_policy_id=$1`, polID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				var exp time.Time
				_ = rows.Scan(&id, &exp)
				out[id] = exp
			}
			return rows.Err()
		})
		return out
	}
	pj := policyJobs()
	// Only lin is a server with updates pending; win is a workstation.
	if len(pj) != 1 {
		t.Fatalf("policy jobs: %v", pj)
	}
	exp, ok := pj[lin]
	if !ok || exp.Sub(nowUTC.Truncate(time.Minute).Add(time.Hour)).Abs() > time.Minute {
		t.Fatalf("policy job for lin should expire when the window closes: %v", pj)
	}
	// The window fires once.
	wk.Tick(ctx)
	if len(policyJobs()) != 1 {
		t.Fatal("policy window fired twice")
	}
	got = c.get(t, "/api/v1/os-update-policies/"+polID, 200)
	if got["last_job_count"].(float64) != 1 || got["last_window_at"] == nil {
		t.Fatalf("policy after run: %v", got)
	}

	// Edit and delete.
	c.req(t, "PUT", "/api/v1/os-update-policies/"+polID, obj{
		"name": "Workstations daily", "enabled": false, "scope_type": "tenant", "device_class": "workstation",
		"schedule_kind": "daily", "start_time": "12:00", "duration_minutes": 120, "timezone": "Europe/Amsterdam",
		"include": "security", "reboot": "never",
	}, 204)
	got = c.get(t, "/api/v1/os-update-policies/"+polID, 200)
	if got["schedule_kind"] != "daily" || got["enabled"] != false || got["next_window_at"] != nil {
		t.Fatalf("after edit: %v", got)
	}
	c.req(t, "DELETE", "/api/v1/os-update-policies/"+polID, nil, 204)
	c.get(t, "/api/v1/os-update-policies/"+polID, 404)
}

// skipOSScan drops the background OS update scans the worker queues for
// every recently seen device, so fake agents in other tests see only the
// commands they wait for (a real agent simply runs the scan alongside).
func skipOSScan(cmd *rmmpb.CommandRequest) *rmmpb.CommandRequest {
	if cmd == nil || cmd.Kind != rmmpb.CommandKind_COMMAND_KIND_SCRIPT {
		return cmd
	}
	var spec struct {
		Body       string            `json:"body"`
		Parameters map[string]string `json:"parameters"`
	}
	if json.Unmarshal(cmd.Spec, &spec) == nil && spec.Parameters["ACTION"] == osupdate.ActionScan &&
		strings.Contains(spec.Body, "rmmagic OS updates") {
		return nil
	}
	return cmd
}

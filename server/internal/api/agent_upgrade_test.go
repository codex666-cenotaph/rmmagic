package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/api/agentupgrade"
	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/storage"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

func TestAgentUpgradeScripts(t *testing.T) {
	lang, body, ok := agentupgrade.Script("linux")
	if !ok || lang != "bash" || !strings.HasPrefix(body, "#!/usr/bin/env bash") {
		t.Fatalf("linux script: %v %q", ok, lang)
	}
	lang, body, ok = agentupgrade.Script("windows")
	if !ok || lang != "batch" || !strings.HasPrefix(body, "@echo off\r\n") ||
		strings.Contains(strings.ReplaceAll(body, "\r\n", ""), "\n") {
		t.Fatalf("windows script must be a CRLF batch file: %v %q", ok, lang)
	}
	// The wrapper finds the PowerShell part by a marker it must not contain
	// literally itself.
	if strings.Count(body, "#PS1") != 1 {
		t.Fatalf("want exactly one #PS1 marker, got %d", strings.Count(body, "#PS1"))
	}
	if _, _, ok := agentupgrade.Script("darwin"); ok {
		t.Fatal("darwin has no remote upgrade")
	}
}

func TestAgentUpgradeIntegration(t *testing.T) {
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
	srv := NewServer(appStore, box, slog.New(slog.NewTextHandler(io.Discard, nil)), false)
	if srv.Blobs, err = storage.NewFS(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	key := newTestKey(t)
	pub := key.Public()
	dir, bins := writeBundle(t, "2.0.0", hybridsig.EncodePublicKeyText(pub))
	if err := srv.RegisterBundledAgents(ctx, dir, base64.StdEncoding.EncodeToString(key.Bytes()), "stable"); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	if r, err := http.Post(ts.URL+"/api/v1/agent-upgrades", "application/json", strings.NewReader(`{"device_ids":[]}`)); err != nil || r.StatusCode != 401 {
		t.Fatalf("anonymous upgrade: %v %v", r.StatusCode, err)
	}

	c := newClient(t, ts.URL)
	c.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	cust := c.post(t, "/api/v1/customers", obj{"name": "Acme"}, 201)
	site := c.post(t, "/api/v1/customers/"+cust["id"].(string)+"/sites", obj{"name": "HQ"}, 201)
	tok := c.post(t, "/api/v1/enrollment-tokens", obj{"site_id": site["id"], "max_uses": 10}, 201)
	enroll := func(host, goos, arch string) string {
		pk := newTestKey(t).Public()
		res := newClient(t, ts.URL).post(t, "/agent/v1/enroll", obj{
			"token": tok["token"], "hostname": host, "os": goos, "arch": arch,
			"agent_version": "0.1.0", "pubkey": hybridsig.EncodePublicKeyText(pk),
		}, 201)
		return res["device_id"].(string)
	}
	linux := enroll("lin", "linux", "amd64")
	win := enroll("win", "windows", "amd64")
	arm := enroll("arm", "linux", "arm64")
	mac := enroll("mac", "darwin", "arm64")

	c.post(t, "/api/v1/agent-upgrades", obj{"device_ids": []string{}}, 400)

	res := c.post(t, "/api/v1/agent-upgrades", obj{"device_ids": []string{linux, win, arm, mac}}, 201)
	if res["queued"].(float64) != 2 {
		t.Fatalf("want 2 queued, got %v", res)
	}
	byHost := map[string]map[string]any{}
	for _, r := range res["results"].([]any) {
		m := r.(map[string]any)
		byHost[m["hostname"].(string)] = m
	}
	if byHost["lin"]["job_id"] == nil || byHost["win"]["job_id"] == nil || byHost["lin"]["version"] != "2.0.0" {
		t.Fatalf("results = %v", byHost)
	}
	if !strings.Contains(byHost["arm"]["skipped"].(string), "linux/arm64") ||
		!strings.Contains(byHost["mac"]["skipped"].(string), "darwin") {
		t.Fatalf("skips = %v / %v", byHost["arm"], byHost["mac"])
	}

	// The job is a built-in script job carrying the catalog sha256 and an
	// exact-version download path that the public endpoint serves.
	var kind, lang string
	var scriptID *uuid.UUID
	var params json.RawMessage
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT kind, script_id, language, parameters FROM jobs WHERE id=$1`,
			byHost["lin"]["job_id"]).Scan(&kind, &scriptID, &lang, &params)
	})
	var p map[string]string
	_ = json.Unmarshal(params, &p)
	if kind != "agent_upgrade" || scriptID != nil || lang != "bash" || p["VERSION"] != "2.0.0" ||
		len(p["SHA256"]) != 64 || !strings.HasPrefix(p["DOWNLOAD_PATH"], "/releases/latest/rmmagent-linux-amd64?") {
		t.Fatalf("job kind=%s script=%v lang=%s params=%v", kind, scriptID, lang, p)
	}
	resp, err := http.Get(ts.URL + p["DOWNLOAD_PATH"])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != string(bins["rmmagent-linux-amd64"]) ||
		resp.Header.Get("X-Rmm-Agent-Sha256") != p["SHA256"] {
		t.Fatalf("download: %d %v", resp.StatusCode, resp.Header)
	}
	if r, _ := http.Get(ts.URL + "/releases/latest/rmmagent-linux-amd64?version=9.9.9"); r.StatusCode != 404 {
		t.Fatalf("unknown version: %d", r.StatusCode)
	}

	jobs := c.get(t, "/api/v1/jobs", 200)["jobs"].([]any)
	kinds := map[string]int{}
	for _, j := range jobs {
		kinds[j.(map[string]any)["kind"].(string)]++
	}
	if kinds["agent_upgrade"] != 2 {
		t.Fatalf("jobs list kinds = %v", kinds)
	}

	// A device that reconnects on the version it was offered counts as
	// updated, which clears a failed offer.
	devID := uuid.MustParse(linux)
	var tenantID uuid.UUID
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT tenant_id FROM devices WHERE id=$1`, devID).Scan(&tenantID)
	})
	var phase, errMsg string
	_ = appStore.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		if err := store.OfferDeviceUpdate(ctx, tx, tenantID, devID, "2.0.0", nil); err != nil {
			return err
		}
		if err := store.SetDeviceUpdatePhase(ctx, tx, devID, "2.0.0", "failed", "no trusted update keys embedded"); err != nil {
			return err
		}
		if err := store.MarkDeviceUpdateApplied(ctx, tx, devID, "1.0.0"); err != nil {
			return err
		}
		u, err := store.GetDeviceUpdate(ctx, tx, devID)
		if err != nil || u.Phase != "failed" {
			t.Fatalf("other version must not clear the failure: %+v %v", u, err)
		}
		if err := store.MarkDeviceUpdateApplied(ctx, tx, devID, "2.0.0"); err != nil {
			return err
		}
		u, err = store.GetDeviceUpdate(ctx, tx, devID)
		phase, errMsg = u.Phase, u.Error
		return err
	})
	if phase != "applied" || errMsg != "" {
		t.Fatalf("after reconnect: phase=%s error=%q", phase, errMsg)
	}

	// The reported case: the offer of a git-describe build failed (agent
	// predates update signing), then the one-time upgrade installed a
	// *newer* build. The device is up to date, so the failed row must
	// clear — and show the version actually running.
	var final store.DeviceUpdate
	_ = appStore.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		if err := store.OfferDeviceUpdate(ctx, tx, tenantID, devID, "0.1.0-66-g7eb1a0e", nil); err != nil {
			return err
		}
		if err := store.SetDeviceUpdatePhase(ctx, tx, devID, "0.1.0-66-g7eb1a0e", "failed", "no trusted update keys embedded"); err != nil {
			return err
		}
		// An older build reconnecting leaves the failure in place.
		if err := store.MarkDeviceUpdateApplied(ctx, tx, devID, "0.1.0-12-g0000000"); err != nil {
			return err
		}
		if u, _ := store.GetDeviceUpdate(ctx, tx, devID); u.Phase != "failed" {
			t.Fatalf("older build must not clear the failure: %+v", u)
		}
		if err := store.MarkDeviceUpdateApplied(ctx, tx, devID, "0.1.0-70-gabcdef1"); err != nil {
			return err
		}
		var err error
		final, err = store.GetDeviceUpdate(ctx, tx, devID)
		return err
	})
	if final.Phase != "applied" || final.Error != "" || final.Version != "0.1.0-70-gabcdef1" {
		t.Fatalf("newer build should clear the stale failure: %+v", final)
	}
}

func TestRollingUpdateIntegration(t *testing.T) {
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
	srv := NewServer(appStore, box, slog.New(slog.NewTextHandler(io.Discard, nil)), false)
	if srv.Blobs, err = storage.NewFS(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	key := newTestKey(t)
	pub := key.Public()
	dir, _ := writeBundle(t, "2.0.0", hybridsig.EncodePublicKeyText(pub))
	if err := srv.RegisterBundledAgents(ctx, dir, base64.StdEncoding.EncodeToString(key.Bytes()), "stable"); err != nil {
		t.Fatal(err)
	}

	gw := gateway.New(appStore, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.Gateway = gw
	wk := worker.New(appStore, slog.New(slog.NewTextHandler(io.Discard, nil)), gw)

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	if r, err := http.Post(ts.URL+"/api/v1/agent-upgrades", "application/json", strings.NewReader(`{"device_ids":[]}`)); err != nil || r.StatusCode != 401 {
		t.Fatalf("anonymous upgrade: %v %v", r.StatusCode, err)
	}

	c := newClient(t, ts.URL)
	c.post(t, "/api/v1/auth/login", obj{"email": "owner@alpha.test", "password": "alpha-owner-pass-1"}, 200)
	cust := c.post(t, "/api/v1/customers", obj{"name": "Acme"}, 201)
	site := c.post(t, "/api/v1/customers/"+cust["id"].(string)+"/sites", obj{"name": "HQ"}, 201)
	tok := c.post(t, "/api/v1/enrollment-tokens", obj{"site_id": site["id"], "max_uses": 10}, 201)
	enroll := func(host, goos, arch string) string {
		pk := newTestKey(t).Public()
		res := newClient(t, ts.URL).post(t, "/agent/v1/enroll", obj{
			"token": tok["token"], "hostname": host, "os": goos, "arch": arch,
			"agent_version": "0.1.0", "pubkey": hybridsig.EncodePublicKeyText(pk),
		}, 201)
		return res["device_id"].(string)
	}
	lin := enroll("lin", "linux", "amd64")
	win := enroll("win", "windows", "amd64")
	enroll("arm", "linux", "arm64") // no release for its platform

	st := c.get(t, "/api/v1/agent-rollout", 200)
	if st["rollout"] != nil || len(st["outdated"].([]any)) != 2 {
		t.Fatalf("before: %v", st)
	}
	ro := c.post(t, "/api/v1/agent-rollout", obj{}, 201)["rollout"].(map[string]any)
	id := ro["id"].(string)
	c.post(t, "/api/v1/agent-rollout", obj{}, 409)

	// Both outdated agents are offline: nothing is offered, the job waits.
	wk.TickRollouts(ctx)
	st = c.get(t, "/api/v1/agent-rollout", 200)
	if r := st["rollout"].(map[string]any); r["status"] != "running" || r["current_device_id"] != nil {
		t.Fatalf("waiting: %v", r)
	}

	c.post(t, "/api/v1/agent-rollout/"+id+"/pause", obj{}, 200)
	c.post(t, "/api/v1/agent-rollout/"+id+"/pause", obj{}, 409)
	c.post(t, "/api/v1/agent-rollout/"+id+"/resume", obj{"skip_failed": true}, 200)

	// Once no agent is outdated anymore, the job completes.
	_ = priv.System(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE devices SET agent_version='2.0.0' WHERE id = ANY($1::uuid[])`,
			[]string{lin, win})
		return err
	})
	wk.TickRollouts(ctx)
	st = c.get(t, "/api/v1/agent-rollout", 200)
	if r := st["rollout"].(map[string]any); r["status"] != "completed" || r["finished_at"] == nil ||
		len(st["outdated"].([]any)) != 0 || st["up_to_date"].(float64) != 2 {
		t.Fatalf("completed: %v", st)
	}
	c.post(t, "/api/v1/agent-rollout/"+id+"/cancel", obj{}, 409)

	// A new job can start once the old one ended, and be cancelled.
	id2 := c.post(t, "/api/v1/agent-rollout", obj{}, 201)["rollout"].(map[string]any)["id"].(string)
	if r := c.post(t, "/api/v1/agent-rollout/"+id2+"/cancel", obj{}, 200)["rollout"].(map[string]any); r["status"] != "cancelled" {
		t.Fatalf("cancel: %v", r)
	}
}

package api

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
	"github.com/codex666-cenotaph/rmmagic/shared/devicesig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
)

// fakeCloudAgent is an enrolled, connected Linux device whose script
// commands the test answers by hand.
type fakeCloudAgent struct {
	t        *testing.T
	ctx      context.Context
	ws       *websocket.Conn
	deviceID string
	name     string
	// waitDone, when set, waits until the server recorded a reply.
	waitDone func(commandID string)
}

type fakeCmd struct {
	req    *rmmpb.CommandRequest
	Body   string
	Params map[string]string
}

func newFakeCloudAgent(t *testing.T, ctx context.Context, baseURL string, alpha *client, siteID, hostname string) *fakeCloudAgent {
	t.Helper()
	tok := alpha.post(t, "/api/v1/enrollment-tokens", obj{"site_id": siteID}, 201)
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	enrolled := newClient(t, baseURL).post(t, "/agent/v1/enroll", obj{
		"token": tok["token"].(string), "hostname": hostname, "os": "linux", "arch": "amd64",
		"agent_version": "0.0.0-test", "pubkey": base64.StdEncoding.EncodeToString(pub),
	}, 201)
	a := &fakeCloudAgent{t: t, ctx: ctx, deviceID: enrolled["device_id"].(string), name: hostname}
	wsURL := strings.Replace(baseURL, "http://", "ws://", 1) + "/agent/v1/connect"
	a.ws, _, err = websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Like the real agent: deploy tasks carry the template (2 MiB limit).
	a.ws.SetReadLimit(2 << 20)
	ch := wsRead(t, ctx, a.ws)
	wsWrite(t, ctx, a.ws, &rmmpb.Envelope{Payload: &rmmpb.Envelope_AuthResponse{AuthResponse: &rmmpb.AuthResponse{
		DeviceId: a.deviceID, Signature: devicesig.SignChallenge(priv, ch.GetAuthChallenge().GetNonce())}}})
	wsWrite(t, ctx, a.ws, &rmmpb.Envelope{Payload: &rmmpb.Envelope_Hello{Hello: &rmmpb.Hello{
		ProtocolVersion: 1, AgentVersion: "0.0.0-test", Os: "linux", Arch: "amd64", Hostname: hostname}}})
	if wsRead(t, ctx, a.ws).GetHelloAck() == nil {
		t.Fatal("expected hello ack")
	}
	return a
}

// next returns the agent's next script command; marker must appear in
// the script body (identifies the action).
func (a *fakeCloudAgent) next(what, marker string) fakeCmd {
	a.t.Helper()
	rctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	defer cancel()
	for {
		env, err := readEnvelope(rctx, a.ws)
		if err != nil {
			a.t.Fatalf("%s: no command for %s: %v", a.name, what, err)
		}
		cmd := skipOSScan(env.GetCommandRequest())
		if cmd == nil {
			continue
		}
		var spec struct {
			Body       string            `json:"body"`
			Parameters map[string]string `json:"parameters"`
		}
		if err := json.Unmarshal(cmd.Spec, &spec); err != nil {
			a.t.Fatal(err)
		}
		if !strings.Contains(spec.Body, marker) {
			a.t.Fatalf("%s: %s: expected a script containing %q, got params %v body %.300q", a.name, what, marker, spec.Parameters, spec.Body[strings.Index(spec.Body, "\n# ")+1:])
		}
		return fakeCmd{req: cmd, Body: spec.Body, Params: spec.Parameters}
	}
}

func (a *fakeCloudAgent) reply(c fakeCmd, ok bool, output string) {
	a.t.Helper()
	st := rmmpb.CommandStatus_COMMAND_STATUS_SUCCEEDED
	var code int32
	if !ok {
		st = rmmpb.CommandStatus_COMMAND_STATUS_FAILED
		code = 1
	}
	wsWrite(a.t, a.ctx, a.ws, &rmmpb.Envelope{MessageId: "r-" + c.req.CommandId, Payload: &rmmpb.Envelope_CommandResult{
		CommandResult: &rmmpb.CommandResult{CommandId: c.req.CommandId, Status: st, ExitCode: code, Output: []byte(output)}}})
	if a.waitDone != nil {
		a.waitDone(c.req.CommandId)
	}
}

// testCloudMigrationFlow drives tenant moves/copies and backups across two
// fake agents: every step must reach the right server's agent with the
// right parameters, and results must move tenant/migration state.
func testCloudMigrationFlow(t *testing.T, baseURL string, alpha, beta *client, siteID string,
	appStore *store.Store, gw *gateway.Gateway, box *secrets.Box) {
	ctx := context.Background()
	gw.Box = box
	waitFor := func(what string, get func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if get() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", what)
	}
	tenant := func(id string) obj { return alpha.get(t, "/api/v1/cloud/tenants/"+id, 200) }
	migration := func(id string) obj { return alpha.get(t, "/api/v1/cloud/migrations/"+id, 200) }
	const hostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"

	alphaTenant := mustTenantOf(t, alpha)
	waitDone := func(id string) { waitJobDone(t, ctx, appStore, alphaTenant, id) }
	src := newFakeCloudAgent(t, ctx, baseURL, alpha, siteID, "src-box")
	dst := newFakeCloudAgent(t, ctx, baseURL, alpha, siteID, "dst-box")
	src.waitDone, dst.waitDone = waitDone, waitDone
	srcID := alpha.post(t, "/api/v1/cloud/servers", obj{"device_id": src.deviceID, "name": "src",
		"public_host": "src.example.test", "data_root": "/srv/a"}, 201)["id"].(string)
	src.reply(src.next("probe", "PROBE_OK"), true, "PROBE_OK\n")
	src.reply(src.next("discover", "DISCOVER_OK"), true, "DISCOVER_OK\n")
	dstID := alpha.post(t, "/api/v1/cloud/servers", obj{"device_id": dst.deviceID, "name": "dst",
		"public_host": "dst.example.test", "data_root": "/srv/b"}, 201)["id"].(string)
	dst.reply(dst.next("probe", "PROBE_OK"), true, "PROBE_OK\n")
	dst.reply(dst.next("discover", "DISCOVER_OK"), true, "DISCOVER_OK\n")

	tn := alpha.post(t, "/api/v1/cloud/tenants", obj{"name": "initech", "display_name": "Initech",
		"admin_email": "admin@initech.test", "admin_password": "initech-admin-pw", "server_id": srcID}, 201)
	tid := tn["id"].(string)
	pc := src.next("provision", "PROVISIONED_OK")
	dbPass := pc.Params["SECRET_DB_PASSWORD"]
	src.reply(pc, true, "PROVISIONED_OK\nCM:post_install=ok\n")
	waitFor("tenant running", func() bool { return tenant(tid)["status"] == "running" })

	// --- backup configuration ---
	dest := alpha.post(t, "/api/v1/cloud/backup/destinations", obj{"name": "nas", "kind": "local",
		"config": obj{"path": "/mnt/backups/"}}, 201)
	destID := dest["id"].(string)
	alpha.post(t, "/api/v1/cloud/backup/destinations", obj{"name": "bad", "kind": "local",
		"config": obj{"path": "/mnt/../etc"}}, 400)
	sftp := alpha.post(t, "/api/v1/cloud/backup/destinations", obj{"name": "offsite", "kind": "sftp",
		"config": obj{"host": "backup.example.test", "user": "rmm", "path": "/backups"}}, 201)
	if !strings.HasPrefix(sftp["public_key"].(string), "ssh-ed25519 ") {
		t.Fatalf("sftp destination should get a generated key: %v", sftp)
	}
	pol := alpha.post(t, "/api/v1/cloud/backup/policies", obj{"name": "nightly", "destination_id": destID,
		"interval_hours": 24, "run_at_hour": 2, "keep_last": 3, "keep_daily": 7, "keep_weekly": 4, "keep_monthly": 0,
		"enabled": true}, 201)
	polID := pol["id"].(string)
	alpha.req(t, "DELETE", "/api/v1/cloud/backup/destinations/"+destID, nil, 409) // used by a policy
	alpha.req(t, "PUT", "/api/v1/cloud/tenants/"+tid+"/backup-policy", obj{"policy_id": polID}, 200)
	alpha.req(t, "DELETE", "/api/v1/cloud/backup/policies/"+polID, nil, 409) // used by a tenant
	beta.get(t, "/api/v1/cloud/backup/destinations", 200)
	if n := len(beta.get(t, "/api/v1/cloud/backup/destinations", 200)["destinations"].([]any)); n != 0 {
		t.Fatalf("beta sees %d destinations", n)
	}
	pw := alpha.post(t, "/api/v1/cloud/backup/destinations/"+destID+"/reveal-password", obj{}, 200)["repo_password"].(string)
	if len(pw) != 40 {
		t.Fatalf("generated repo password length %d", len(pw))
	}

	// Reachability check from the target server.
	alpha.post(t, "/api/v1/cloud/backup/destinations/"+destID+"/test", obj{"server_id": dstID}, 202)
	chk := dst.next("backup check", "CHECK_OK")
	if chk.Params["BACKUP_REPO"] != "/mnt/backups/.rmmagic-reachability" || chk.Params["SECRET_RESTIC_PASSWORD"] != pw {
		t.Fatalf("check params: %v", chk.Params)
	}
	dst.reply(chk, true, "CM:reachable=1\nCHECK_OK\n")
	waitFor("reachability recorded", func() bool {
		ds := alpha.get(t, "/api/v1/cloud/backup/destinations", 200)["destinations"].([]any)
		for _, d := range ds {
			d := d.(map[string]any)
			if d["id"] == destID {
				r := d["reachability"].([]any)
				return len(r) == 1 && r[0].(map[string]any)["ok"] == true
			}
		}
		return false
	})

	// --- S3 with temporary keys: the long-lived key stays on the RMM server ---
	var stsDeny atomic.Bool
	var stsCalls atomic.Int32
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		stsCalls.Add(1)
		if stsDeny.Load() || !strings.Contains(r.Header.Get("Authorization"), "Credential=AKIDLONGLIVEDKEY1/") {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `<ErrorResponse><Error><Code>AccessDenied</Code><Message>role not assumable</Message></Error></ErrorResponse>`)
			return
		}
		fmt.Fprintf(w, `<AssumeRoleResponse><AssumeRoleResult><Credentials><AccessKeyId>ASIATEMPKEY</AccessKeyId>`+
			`<SecretAccessKey>temp-secret</SecretAccessKey><SessionToken>tok-%s</SessionToken>`+
			`<Expiration>%s</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>`,
			r.PostForm.Get("RoleSessionName"), time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	}))
	defer sts.Close()
	s3Dest := obj{"name": "s3-temp", "kind": "s3", "s3_access_key": "AKIDLONGLIVEDKEY1", "s3_secret_key": "long-lived-secret-1",
		"config": obj{"endpoint": "https://s3.nas.example.test", "bucket": "rmm-backups", "credentials": "sts",
			"sts_endpoint": sts.URL, "session_hours": 2}}
	stsDeny.Store(true)
	alpha.post(t, "/api/v1/cloud/backup/destinations", s3Dest, 400) // STS refuses: not saved
	stsDeny.Store(false)
	s3ID := alpha.post(t, "/api/v1/cloud/backup/destinations", s3Dest, 201)["id"].(string)
	alpha.post(t, "/api/v1/cloud/backup/destinations/"+s3ID+"/test", obj{"server_id": dstID}, 202)
	s3chk := dst.next("s3 check", "CHECK_OK")
	if s3chk.Params["SECRET_AWS_ACCESS_KEY_ID"] != "ASIATEMPKEY" || s3chk.Params["SECRET_AWS_SECRET_ACCESS_KEY"] != "temp-secret" ||
		s3chk.Params["SECRET_AWS_SESSION_TOKEN"] != "tok-rmmagic-.rmmagic-reachability" || s3chk.Params["BACKUP_S3_STS"] != "1" {
		t.Fatalf("s3 check params: %v", s3chk.Params)
	}
	// Neither the long-lived nor the temporary key is in the database.
	if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE parameters::text LIKE '%AKIDLONGLIVED%'
			OR parameters::text LIKE '%ASIATEMPKEY%' OR parameters::text LIKE '%SECRET_AWS%'`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("%d jobs hold S3 keys", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	dst.reply(s3chk, true, "CM:reachable=1\nCHECK_OK\n")
	s3Reach := func() map[string]any {
		for _, d := range alpha.get(t, "/api/v1/cloud/backup/destinations", 200)["destinations"].([]any) {
			d := d.(map[string]any)
			if d["id"] == s3ID {
				if d["sts_url"] != sts.URL {
					t.Fatalf("sts_url = %v", d["sts_url"])
				}
				if r := d["reachability"].([]any); len(r) == 1 {
					return r[0].(map[string]any)
				}
			}
		}
		return nil
	}
	waitFor("s3 reachable", func() bool { r := s3Reach(); return r != nil && r["ok"] == true })
	// STS down when the task is sent: it fails on the RMM server, never
	// reaching the agent with a key (and never with the long-lived one).
	stsDeny.Store(true)
	alpha.post(t, "/api/v1/cloud/backup/destinations/"+s3ID+"/test", obj{"server_id": dstID}, 202)
	waitFor("sts failure recorded", func() bool {
		r := s3Reach()
		return r != nil && r["ok"] == false && strings.Contains(fmt.Sprint(r["error"]), "role not assumable")
	})
	stsDeny.Store(false)
	alpha.req(t, "DELETE", "/api/v1/cloud/backup/destinations/"+s3ID, nil, 200)

	// Manual backup on the tenant's server.
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/backup", obj{}, 202)
	bk := src.next("backup", "BACKUP_OK")
	repo := "/mnt/backups/initech-" + tid[:8]
	if bk.Params["BACKUP_REPO"] != repo || bk.Params["HOST_TAG"] != tid || bk.Params["KEEP_DAILY"] != "7" ||
		bk.Params["DATA_PATH"] != "/srv/a/initech" {
		t.Fatalf("backup params: %v", bk.Params)
	}
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/backup", obj{}, 409) // one at a time
	snap := "4f1c2a9be0d55d2c8a6a1f0e2d3c4b5a6978877665544332211000ffeeddccbb"
	src.reply(bk, true, "CM:consistency=dump\nCM:snapshot="+snap+"\nCM:added_bytes=1048576\nCM:total_bytes=5242880\n"+
		"CM:snap="+snap+"|2026-11-30T02:00:05.123456789Z\nBACKUP_OK\n")
	var backupID string
	waitFor("backup recorded", func() bool {
		bs := alpha.get(t, "/api/v1/cloud/tenants/"+tid+"/backups", 200)["backups"].([]any)
		if len(bs) != 1 {
			return false
		}
		b := bs[0].(map[string]any)
		backupID, _ = b["id"].(string)
		return b["status"] == "succeeded" && b["snapshot_id"] == snap && b["total_bytes"] == float64(5242880)
	})
	if lb, _ := tenant(tid)["last_backup"].(map[string]any); lb == nil || lb["snapshot_id"] != snap {
		t.Fatalf("tenant last_backup = %v", lb)
	}

	// --- move src → dst ---
	alpha.post(t, "/api/v1/cloud/migrations", obj{"tenant_ids": []string{tid}, "target_server_id": srcID, "mode": "move"}, 409)
	mv := alpha.post(t, "/api/v1/cloud/migrations", obj{"tenant_ids": []string{tid}, "target_server_id": dstID, "mode": "move"}, 202)
	migID := mv["migration_ids"].([]any)[0].(string)
	if tenant(tid)["status"] != "migrating" {
		t.Fatal("moving tenant must be 'migrating'")
	}
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/action", obj{"action": "stop"}, 409)
	alpha.req(t, "DELETE", "/api/v1/cloud/tenants/"+tid+"?force=true", nil, 409)
	alpha.post(t, "/api/v1/cloud/migrations", obj{"tenant_ids": []string{tid}, "target_server_id": dstID, "mode": "copy"}, 409)

	prep := dst.next("prepare", "PREPARE_OK")
	if prep.Params["DATA_PATH"] != "/srv/b/initech" || prep.Params["MIGRATION_ID"] != migID ||
		!strings.HasPrefix(prep.Params["AUTH_KEY"], "ssh-ed25519 ") || prep.Params["BACKUP_REPO"] != repo {
		t.Fatalf("prepare params: %v", prep.Params)
	}
	if strings.Contains(prep.Params["AUTH_KEY"], "PRIVATE") || !strings.Contains(prep.Params["SECRET_SSH_KEY"], "OPENSSH PRIVATE KEY") {
		t.Fatal("prepare gets the public key to authorize, and the private key only as a secret for its login test")
	}
	dst.reply(prep, true, "CM:ssh_port=2222\nCM:host_key="+hostKey+"\nCM:addresses=10.0.0.12 dst.example.test bogus\nCM:backup_ok=1\nPREPARE_OK\n")

	sync := src.next("live sync", "SYNC_OK")
	if sync.Params["MODE"] != "live" || sync.Params["TARGET_HOSTS"] != "dst.example.test 10.0.0.12" || sync.Params["TARGET_PORT"] != "2222" ||
		sync.Params["TARGET_PATH"] != "/srv/b/initech" || sync.Params["HOST_KEY"] != hostKey ||
		!strings.Contains(sync.Params["SECRET_SSH_KEY"], "OPENSSH PRIVATE KEY") || sync.Params["WAS_RUNNING"] != "1" {
		t.Fatalf("sync params: %v", sync.Params)
	}
	if m := migration(migID); m["stage"] != "sync" || m["status"] != "running" {
		t.Fatalf("migration during sync: %v", m)
	}
	// A slow pass asks for another live pass before freezing. The name
	// didn't work, the target's own address did: later passes use it.
	src.reply(sync, true, "CM:transfer_host=10.0.0.12\nCM:pass_seconds=300\nCM:bytes=1000000\nSYNC_OK\n")
	sync2 := src.next("live sync 2", "SYNC_OK")
	if sync2.Params["TARGET_HOSTS"] != "10.0.0.12" {
		t.Fatalf("second pass candidates: %q", sync2.Params["TARGET_HOSTS"])
	}
	src.reply(sync2, true, "CM:pass_seconds=4\nCM:bytes=2000\nSYNC_OK\n")

	final := src.next("final sync", "FINAL_SYNC_OK")
	if final.Params["MODE"] != "final" || final.Params["KIND"] != "move" {
		t.Fatalf("final params: %v", final.Params)
	}
	alpha.post(t, "/api/v1/cloud/migrations/"+migID+"/cancel", obj{}, 409) // frozen: too late
	src.reply(final, true, fmt.Sprintf("CM:frozen_at=%d\nCM:bytes=300\nFINAL_SYNC_OK\n", time.Now().Unix()))

	fin := dst.next("finalize", "PROVISIONED_OK")
	if fin.Params["MIGRATION_ID"] != migID || fin.Params["PUBLIC_HOST"] != "dst.example.test" ||
		fin.Params["DATA_PATH"] != "/srv/b/initech" || fin.Params["VAR_NC_PORT"] != "8100" ||
		fin.Params["SECRET_DB_PASSWORD"] != dbPass || fin.Params["STOP_AFTER"] != "" {
		t.Fatalf("finalize params: %v", fin.Params)
	}
	dst.reply(fin, true, "PROVISIONED_OK\nCM:post_install=ok\nPOST_INSTALL_OK\n")
	waitFor("move done", func() bool { return migration(migID)["status"] == "succeeded" })
	moved := tenant(tid)
	if moved["server_id"] != dstID || moved["status"] != "running" || moved["data_path"] != "/srv/b/initech" ||
		moved["url"] != "http://dst.example.test:8100" || moved["backup_policy_id"] != polID {
		t.Fatalf("moved tenant: %v", moved)
	}
	m := migration(migID)
	if m["transferred_bytes"] != float64(1002300) || m["downtime_seconds"] == nil || m["live_passes"] != float64(2) {
		t.Fatalf("migration record: %v", m)
	}
	// The private transfer key is gone everywhere once applied.
	if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE parameters::text LIKE '%PRIVATE KEY%'`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("%d jobs still hold the transfer key", n)
		}
		var sealed []byte
		if err := tx.QueryRow(ctx, `SELECT ssh_key_sealed FROM cloud_migrations WHERE id = $1`, migID).Scan(&sealed); err != nil {
			return err
		}
		if sealed != nil {
			return fmt.Errorf("sealed transfer key kept after the migration")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Backups now run on the new server, into the same repository.
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/backup", obj{}, 202)
	bk2 := dst.next("backup on target", "BACKUP_OK")
	if bk2.Params["BACKUP_REPO"] != repo || bk2.Params["DATA_PATH"] != "/srv/b/initech" {
		t.Fatalf("post-move backup params: %v", bk2.Params)
	}
	dst.reply(bk2, false, "ERROR: backup destination unreachable\nCM:restic_error=connection refused\n")
	waitFor("failed backup recorded", func() bool {
		bs := alpha.get(t, "/api/v1/cloud/tenants/"+tid+"/backups", 200)["backups"].([]any)
		return len(bs) == 2 && bs[0].(map[string]any)["status"] == "failed" &&
			strings.Contains(fmt.Sprint(bs[0].(map[string]any)["error"]), "connection refused")
	})

	// --- restore the first snapshot in place ---
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/restore", obj{"backup_id": backupID}, 202)
	rs := dst.next("restore", "RESTORE_DONE")
	if rs.Params["SNAPSHOT"] != snap || rs.Params["BACKUP_REPO"] != repo || rs.Params["VAR_NC_PORT"] != "8100" {
		t.Fatalf("restore params: %v", rs.Params)
	}
	if !strings.Contains(rs.Body, "PROVISIONED_OK") {
		t.Fatal("restore must redeploy the stack afterwards")
	}
	if tenant(tid)["status"] != "restoring" {
		t.Fatal("tenant must be 'restoring'")
	}
	dst.reply(rs, true, "CM:restored="+snap+"\nPROVISIONED_OK\nCM:post_install=ok\nPOST_INSTALL_OK\n")
	waitFor("restored", func() bool { return tenant(tid)["status"] == "running" })

	// --- single files from that snapshot, into the running stack ---
	sbase := "/api/v1/cloud/tenants/" + tid + "/backups/" + backupID
	taskResult := func(id string) map[string]any {
		var res map[string]any
		waitFor("task "+id, func() bool {
			res, _ = alpha.get(t, "/api/v1/cloud/tasks/"+id, 200)["result"].(map[string]any)
			return res != nil
		})
		return res
	}
	src0 := "/srv/a/initech" // the snapshot was taken on the first server
	lsr := alpha.post(t, sbase+"/ls", obj{"path": nil}, 202)
	ls := dst.next("snapshot ls", "snapshot_ls")
	if ls.Params["SNAPSHOT"] != snap || ls.Params["BACKUP_REPO"] != repo || ls.Params["HOST_TAG"] != tid ||
		ls.Params["REL"] != "nextcloud-data/data" || ls.Params["FALLBACK_ROOT"] != "1" {
		t.Fatalf("ls params: %v", ls.Params)
	}
	dst.reply(ls, true, "CM:src="+src0+"\nCM:listed=nextcloud-data/data\n"+
		`CM:node={"name":"data","type":"dir","path":"`+src0+`/nextcloud-data/data","message_type":"node"}`+"\n"+
		`CM:node={"name":"x.txt","type":"file","path":"`+src0+`/nextcloud-data/data/x.txt","size":3,"mtime":"2026-11-30T01:00:00Z"}`+"\n"+
		`CM:node={"name":"alice","type":"dir","path":"`+src0+`/nextcloud-data/data/alice"}`+"\n"+
		`CM:node={"name":"deep","type":"file","path":"`+src0+`/nextcloud-data/data/alice/deep"}`+"\n")
	lres := taskResult(lsr["task_id"].(string))
	if es, _ := lres["entries"].([]any); lres["ok"] != true || lres["path"] != "nextcloud-data/data" || len(es) != 2 ||
		es[0].(map[string]any)["path"] != "nextcloud-data/data/alice" || es[1].(map[string]any)["size"] != float64(3) {
		t.Fatalf("ls result: %v", lres)
	}
	alpha.post(t, sbase+"/ls", obj{"path": "../etc"}, 400)
	alpha.post(t, sbase+"/find", obj{"query": "*"}, 400)
	fdr := alpha.post(t, sbase+"/find", obj{"query": "report"}, 202)
	fd := dst.next("snapshot find", "snapshot_find")
	if fd.Params["QUERY"] != "report" || fd.Params["SNAPSHOT"] != snap {
		t.Fatalf("find params: %v", fd.Params)
	}
	dst.reply(fd, true, "CM:src="+src0+"\n"+
		`CM:match={"path":"`+src0+`/nextcloud-data/data/alice/files/Report.odt","type":"file","size":9}],"hits":1}]`+"\n")
	fres := taskResult(fdr["task_id"].(string))
	if ms, _ := fres["matches"].([]any); fres["query"] != "report" || len(ms) != 1 ||
		ms[0].(map[string]any)["name"] != "Report.odt" {
		t.Fatalf("find result: %v", fres)
	}

	// Refused: managed files, the database folder in overwrite mode, a
	// failed backup, a bad stamp.
	alpha.post(t, sbase+"/restore-files", obj{"paths": []string{".env"}, "mode": "beside"}, 400)
	alpha.post(t, sbase+"/restore-files", obj{"paths": []string{"x"}, "mode": "beside", "stamp": "now"}, 400)
	bs := alpha.get(t, "/api/v1/cloud/tenants/"+tid+"/backups", 200)["backups"].([]any)
	var failedID string
	for _, b := range bs {
		if b.(map[string]any)["status"] == "failed" {
			failedID = b.(map[string]any)["id"].(string)
		}
	}
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/backups/"+failedID+"/restore-files",
		obj{"paths": []string{"x"}, "mode": "beside"}, 409)
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/backups/"+failedID+"/ls", obj{}, 409)

	alpha.post(t, sbase+"/restore-files", obj{"mode": "beside", "stamp": "2026-12-04 10.15",
		"paths": []string{"nextcloud-data/data/alice/files/Docs", "nextcloud-data/data/alice/files/Docs/a.txt", "nextcloud-data/data/bob/files/b.txt"}}, 202)
	fr := dst.next("file restore", "FILE_RESTORE_OK")
	if fr.Params["PATHS"] != "nextcloud-data/data/alice/files/Docs\nnextcloud-data/data/bob/files/b.txt" ||
		fr.Params["MODE"] != "beside" || fr.Params["STAMP"] != "2026-12-04 10.15" || fr.Params["SNAPSHOT"] != snap ||
		fr.Params["DATA_PATH"] != "/srv/b/initech" || fr.Params["POST_FILE_RESTORE_B64"] == "" {
		t.Fatalf("file restore params: %v", fr.Params)
	}
	if tenant(tid)["status"] != "running" {
		t.Fatal("a file restore must leave the stack running")
	}
	alpha.post(t, sbase+"/restore-files", obj{"paths": []string{"x"}, "mode": "beside"}, 409) // one at a time
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/backup", obj{}, 409)
	dst.reply(fr, true, "CM:restored_path=nextcloud-data/data/alice/files/Restored 2026-12-04 10.15/Docs\n"+
		"CM:restored_count=1\nCM:missing=1\nCM:post_file_restore=ok\nFILE_RESTORE_OK\n")
	waitFor("file restore recorded", func() bool {
		b := alpha.get(t, "/api/v1/cloud/tenants/"+tid+"/backups", 200)["backups"].([]any)[0].(map[string]any)
		ps, _ := b["paths"].([]any)
		return b["kind"] == "file_restore" && b["status"] == "succeeded" && b["restore_mode"] == "beside" &&
			b["source_snapshot"] == snap && len(ps) == 1 &&
			ps[0] == "nextcloud-data/data/alice/files/Restored 2026-12-04 10.15/Docs" &&
			strings.Contains(fmt.Sprint(b["error"]), "1 selected item(s) were not in the snapshot")
	})
	if tenant(tid)["status"] != "running" {
		t.Fatal("tenant status changed by a file restore")
	}
	// Looking into a customer's files is audited: who opened which folder
	// and searched for what, in which snapshot.
	seen := map[string]bool{}
	for _, e := range alpha.get(t, "/api/v1/audit?limit=200", 200)["entries"].([]any) {
		m := e.(map[string]any)
		d, _ := m["details"].(map[string]any)
		if m["target_id"] != tid || m["actor_name"] == "" || d["snapshot"] != snap {
			continue
		}
		switch m["action"] {
		case "cloud.tenant.snapshot_browse":
			seen["browse "+fmt.Sprint(d["path"])] = true
		case "cloud.tenant.snapshot_search":
			seen["search "+fmt.Sprint(d["query"])] = true
		case "cloud.tenant.file_restore":
			seen["restore "+fmt.Sprint(d["mode"])] = true
		}
	}
	for _, want := range []string{"browse nextcloud-data/data", "search report", "restore beside"} {
		if !seen[want] {
			t.Errorf("audit log has no %q: %v", want, seen)
		}
	}
	if seen["browse ../etc"] || seen["search *"] {
		t.Error("refused requests must not be audited as views")
	}

	// --- copy dst → src with manual cutover, copy left stopped ---
	cp := alpha.post(t, "/api/v1/cloud/migrations", obj{"tenant_ids": []string{tid}, "target_server_id": srcID,
		"mode": "copy", "auto_cutover": false, "target_names": obj{tid: "initech-dr"}}, 202)
	cpID := cp["migration_ids"].([]any)[0].(string)
	cm := migration(cpID)
	copyID := cm["target_tenant_id"].(string)
	if c := tenant(copyID); c["name"] != "initech-dr" || c["status"] != "migrating" || c["server_id"] != srcID {
		t.Fatalf("copy record: %v", c)
	}
	if tenant(tid)["status"] != "running" {
		t.Fatal("a copy must leave the source running")
	}
	prep = src.next("copy prepare", "PREPARE_OK")
	if prep.Params["DATA_PATH"] != "/srv/a/initech-dr" || prep.Params["BACKUP_KIND"] != "" {
		t.Fatalf("copy prepare params: %v", prep.Params)
	}
	src.reply(prep, true, "CM:ssh_port=22\nCM:host_key="+hostKey+"\nPREPARE_OK\n")
	sync = dst.next("copy sync", "SYNC_OK")
	dst.reply(sync, true, "CM:pass_seconds=3\nCM:bytes=10\nSYNC_OK\n")
	waitFor("copy ready", func() bool { return migration(cpID)["stage"] == "ready" })
	alpha.post(t, "/api/v1/cloud/migrations/"+cpID+"/cutover", obj{}, 202)
	sync = dst.next("copy sync at cutover", "SYNC_OK")
	dst.reply(sync, true, "CM:pass_seconds=1\nCM:bytes=5\nSYNC_OK\n")
	final = dst.next("copy final", "FINAL_SYNC_OK")
	if final.Params["KIND"] != "copy" {
		t.Fatalf("copy final params: %v", final.Params)
	}
	now := time.Now().Unix()
	dst.reply(final, true, fmt.Sprintf("CM:frozen_at=%d\nCM:unfrozen_at=%d\nFINAL_SYNC_OK\n", now, now+2))
	fin = src.next("copy finalize", "PROVISIONED_OK")
	if fin.Params["NAME"] != "initech-dr" || fin.Params["STOP_AFTER"] != "1" || fin.Params["SECRET_DB_PASSWORD"] != dbPass {
		t.Fatalf("copy finalize params: %v", fin.Params)
	}
	src.reply(fin, true, "PROVISIONED_OK\nCM:post_install=ok\nCM:stopped=1\nPOST_INSTALL_OK\n")
	waitFor("copy done", func() bool { return migration(cpID)["status"] == "succeeded" })
	if c := tenant(copyID); c["status"] != "stopped" || c["backup_policy_id"] != nil {
		t.Fatalf("finished copy: %v", c)
	}
	if d := migration(cpID)["downtime_seconds"]; d != float64(2) {
		t.Fatalf("copy downtime = %v", d)
	}

	// --- a move that fails at finalize rolls back to the source ---
	mv = alpha.post(t, "/api/v1/cloud/migrations", obj{"tenant_ids": []string{tid}, "target_server_id": srcID, "mode": "move"}, 202)
	failID := mv["migration_ids"].([]any)[0].(string)
	prep = src.next("prepare 3", "PREPARE_OK")
	src.reply(prep, true, "CM:ssh_port=22\nCM:host_key="+hostKey+"\nCM:backup_ok=0\nCM:restic_error=no route to host\nPREPARE_OK\n")
	sync = dst.next("sync 3", "SYNC_OK")
	dst.reply(sync, true, "CM:pass_seconds=1\nSYNC_OK\n")
	final = dst.next("final 3", "FINAL_SYNC_OK")
	dst.reply(final, true, "FINAL_SYNC_OK\n")
	fin = src.next("finalize 3", "PROVISIONED_OK")
	if fin.Params["VAR_NC_PORT"] != "8101" { // 8100 is the copy's
		t.Fatalf("finalize 3 ports: %v", fin.Params)
	}
	src.reply(fin, false, "ERROR: docker compose up failed\n")
	rb := dst.next("rollback", "LIFECYCLE_OK")
	if rb.Params["OP"] != "start" || rb.Params["DATA_PATH"] != "/srv/b/initech" {
		t.Fatalf("rollback params: %v", rb.Params)
	}
	dst.reply(rb, true, "LIFECYCLE_OK\n")
	rv := src.next("revoke", "REVOKE_OK")
	if rv.Params["PURGE"] != "1" || rv.Params["MIGRATION_ID"] != failID || rv.Params["DATA_PATH"] != "/srv/a/initech" ||
		rv.Params["SSHD_LOG_SINCE"] != "" {
		t.Fatalf("revoke params: %v", rv.Params)
	}
	src.reply(rv, true, "REVOKE_OK\n")
	waitFor("move failed", func() bool { return migration(failID)["status"] == "failed" })
	back := tenant(tid)
	if back["status"] != "running" || back["server_id"] != dstID || back["backup_policy_id"] != polID ||
		!strings.Contains(fmt.Sprint(back["last_error"]), "docker compose up failed") {
		t.Fatalf("tenant after failed move: %v", back)
	}
	fm := migration(failID)
	if fm["failed_stage"] != "finalize" || len(fm["warnings"].([]any)) != 1 {
		t.Fatalf("failed migration: %v", fm)
	}

	// --- a queued/early migration can be cancelled ---
	mv = alpha.post(t, "/api/v1/cloud/migrations", obj{"tenant_ids": []string{tid}, "target_server_id": srcID,
		"mode": "move", "auto_cutover": false}, 202)
	cancelID := mv["migration_ids"].([]any)[0].(string)
	prep = src.next("prepare 4", "PREPARE_OK")
	alpha.post(t, "/api/v1/cloud/migrations/"+cancelID+"/cancel", obj{}, 202)
	src.reply(prep, true, "CM:ssh_port=22\nCM:host_key="+hostKey+"\nPREPARE_OK\n")
	rv = src.next("revoke after cancel", "REVOKE_OK")
	src.reply(rv, true, "REVOKE_OK\n")
	waitFor("cancelled", func() bool { return migration(cancelID)["status"] == "cancelled" })
	if back := tenant(tid); back["status"] != "running" || back["last_error"] != nil {
		t.Fatalf("tenant after cancel: %v", back)
	}

	// --- pre-flight test: the real transfer path, the tenant untouched ---
	pf := alpha.post(t, "/api/v1/cloud/migrations/preflight", obj{"tenant_ids": []string{tid}, "target_server_id": srcID, "mode": "move"}, 202)
	pfID := pf["migration_ids"].([]any)[0].(string)
	if tn := tenant(tid); tn["status"] != "running" || tn["migration_id"] != nil {
		t.Fatalf("a test must not touch the tenant: %v", tn)
	}
	for _, x := range alpha.get(t, "/api/v1/cloud/migrations", 200)["migrations"].([]any) {
		if x.(map[string]any)["id"] == pfID {
			t.Fatal("tests are not listed with real migrations")
		}
	}
	folder := "/srv/a/rmmagic-preflight-" + pfID[:8]
	prep = src.next("preflight prepare", "PREPARE_OK")
	if prep.Params["PREFLIGHT"] != "1" || prep.Params["DATA_PATH"] != folder || prep.Params["CHECK_PATH"] != "/srv/a/initech" ||
		prep.Params["BACKUP_REPO"] != repo {
		t.Fatalf("preflight prepare params: %v", prep.Params)
	}
	src.reply(prep, true, "CM:check=target_folder|ok|Target folder|free\nCM:check=sshd|ok|SSH server|port 22\n"+
		"CM:ssh_port=22\nCM:host_key="+hostKey+"\nCM:check=key_login|ok|Transfer key|accepted\nCM:backup_ok=1\nPREPARE_OK\n")
	sync = dst.next("preflight copy", "TEST_OK")
	if sync.Params["MODE"] != "test" || sync.Params["TARGET_PATH"] != folder || sync.Params["DATA_PATH"] != "/srv/b/initech" {
		t.Fatalf("preflight sync params: %v", sync.Params)
	}
	dst.reply(sync, true, "CM:check=ssh|ok|SSH from the source|logged in\nCM:check=size|ok|Tenant size|2 GB\n"+
		"CM:check_value=size|2097152\nCM:check=copy|ok|Test copy|16 MB in 0.2 s\nCM:check_value=copy|abc123\nTEST_OK\n")
	rv = src.next("preflight verify", "REVOKE_OK")
	if rv.Params["VERIFY_SHA"] != "abc123" || rv.Params["NEED_KB"] != "2097152" || rv.Params["DATA_PATH"] != folder ||
		rv.Params["CHECK_PATH"] != "/srv/a/initech" || rv.Params["PURGE"] != "1" {
		t.Fatalf("preflight verify params: %v", rv.Params)
	}
	src.reply(rv, true, "CM:check=integrity|ok|Copy integrity|preserved\nCM:check=disk|ok|Disk space|plenty\nREVOKE_OK\n")
	waitFor("preflight passed", func() bool { return migration(pfID)["status"] == "succeeded" })
	ids := []string{}
	for _, c := range migration(pfID)["checks"].([]any) {
		c := c.(map[string]any)
		if c["status"] != "ok" {
			t.Fatalf("check %v", c)
		}
		ids = append(ids, c["id"].(string))
	}
	if strings.Join(ids, ",") != "source_online,target_online,target_folder,sshd,key_login,ssh,size,copy,integrity,disk" {
		t.Fatalf("checks = %v", ids)
	}
	// A test of a copy whose name is taken, with too little disk: failed,
	// listing what failed.
	pf = alpha.post(t, "/api/v1/cloud/migrations/preflight", obj{"tenant_ids": []string{tid}, "target_server_id": srcID,
		"mode": "copy", "target_names": obj{tid: "initech-dr"}}, 202)
	pf2 := pf["migration_ids"].([]any)[0].(string)
	prep = src.next("preflight 2 prepare", "PREPARE_OK")
	src.reply(prep, true, "CM:ssh_port=22\nCM:host_key="+hostKey+"\nPREPARE_OK\n")
	sync = dst.next("preflight 2 copy", "TEST_OK")
	dst.reply(sync, true, "CM:check=copy|ok|Test copy|ok\nCM:check_value=copy|abc\nTEST_OK\n")
	rv = src.next("preflight 2 verify", "REVOKE_OK")
	src.reply(rv, true, "CM:check=disk|fail|Disk space|needs 2 GB, only 1 GB free\nREVOKE_OK\n")
	waitFor("preflight 2 failed", func() bool { return migration(pf2)["status"] == "failed" })
	if e := fmt.Sprint(migration(pf2)["error"]); !strings.Contains(e, "Copy's tenant ID") || !strings.Contains(e, "Disk space") {
		t.Fatalf("preflight 2 error: %s", e)
	}

	// --- a refused transfer: the target's sshd log ends up in the error ---
	mv = alpha.post(t, "/api/v1/cloud/migrations", obj{"tenant_ids": []string{tid}, "target_server_id": srcID, "mode": "move"}, 202)
	refusedID := mv["migration_ids"].([]any)[0].(string)
	prep = src.next("prepare 6", "PREPARE_OK")
	src.reply(prep, true, "CM:ssh_port=22\nCM:host_key="+hostKey+"\nCM:key_test=ok\nPREPARE_OK\n")
	sync = dst.next("sync 6", "SYNC_OK")
	dst.reply(sync, false, "ERROR: cannot reach the target over SSH from this server — src.example.test: sshd refused the transfer key for root\n")
	rv = src.next("revoke 6", "REVOKE_OK")
	if rv.Params["SSHD_LOG_SINCE"] == "" {
		t.Fatalf("revoke after a refused transfer must collect the sshd log: %v", rv.Params)
	}
	src.reply(rv, true, "CM:sshd_log=User root from 10.0.1.12 not allowed because not listed in AllowUsers\nREVOKE_OK\n")
	waitFor("refused move failed", func() bool { return migration(refusedID)["status"] == "failed" })
	if e := fmt.Sprint(migration(refusedID)["error"]); !strings.Contains(e, "not listed in AllowUsers") {
		t.Fatalf("error lacks the sshd reason: %s", e)
	}

	// --- a stuck migration: abort only once its server stops answering ---
	mv = alpha.post(t, "/api/v1/cloud/migrations", obj{"tenant_ids": []string{tid}, "target_server_id": srcID, "mode": "move"}, 202)
	stuckID := mv["migration_ids"].([]any)[0].(string)
	prep = src.next("prepare 5", "PREPARE_OK") // never answered
	if r := migration(stuckID)["stuck_reason"]; r != "" {
		t.Fatalf("fresh step reported stuck: %v", r)
	}
	alpha.post(t, "/api/v1/cloud/migrations/"+stuckID+"/abort", obj{}, 409)
	// Clean up on the target keeps the in-flight copy and its key.
	alpha.post(t, "/api/v1/cloud/servers/"+srcID+"/cleanup", obj{}, 202)
	cl := src.next("cleanup", "CLEANUP_OK")
	if !strings.Contains(" "+cl.Params["KEEP"]+" ", " initech ") || !strings.Contains(cl.Params["ACTIVE_MIGRATIONS"], stuckID) {
		t.Fatalf("cleanup params during a move: %v", cl.Params)
	}
	src.reply(cl, true, "CLEANUP_OK\n")
	setLastSeen := func(deviceID string, ago time.Duration) {
		t.Helper()
		if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE devices SET last_seen_at = $2 WHERE id = $1`, deviceID, time.Now().Add(-ago))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setLastSeen(src.deviceID, 10*time.Minute)
	if r := migration(stuckID)["stuck_reason"]; !strings.Contains(fmt.Sprint(r), "offline") {
		t.Fatalf("stuck_reason = %v", r)
	}
	alpha.post(t, "/api/v1/cloud/migrations/"+stuckID+"/abort", obj{}, 202)
	src.next("revoke after abort", "REVOKE_OK") // the clean-up step gets stuck too
	if m := migration(stuckID); m["status"] != "running" || m["stage"] != "revoke" {
		t.Fatalf("after abort: %v", m)
	}
	alpha.post(t, "/api/v1/cloud/migrations/"+stuckID+"/abort", obj{}, 202)
	sm := migration(stuckID)
	if sm["status"] != "failed" || !strings.Contains(fmt.Sprint(sm["error"]), "aborted by owner@alpha.test") ||
		!strings.Contains(fmt.Sprint(sm["warnings"]), "cleaning up the target failed") {
		t.Fatalf("aborted migration: %v", sm)
	}
	if back := tenant(tid); back["status"] != "running" || back["server_id"] != dstID {
		t.Fatalf("tenant after aborted move: %v", back)
	}
	// A late result of an aborted step is ignored.
	src.reply(prep, true, "CM:ssh_port=22\nCM:host_key="+hostKey+"\nPREPARE_OK\n")
	time.Sleep(200 * time.Millisecond)
	if migration(stuckID)["status"] != "failed" {
		t.Fatal("late result revived an aborted migration")
	}
	setLastSeen(src.deviceID, 0)

	// --- pinned images: the first deploy records digests, later ones pin them ---
	dg := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	// image returns a tenant's pinned image (ref, digest) for a variable.
	image := func(id, key string) (any, any) {
		im, _ := tenant(id)["images"].(map[string]any)[key].(map[string]any)
		return im["ref"], im["digest"]
	}
	if ref, d := image(tid, "NC_IMAGE"); ref != "nextcloud:28-apache" || d != nil {
		t.Fatalf("images before any recorded deploy: %v %v", ref, d)
	}
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/action", obj{"action": "redeploy"}, 202)
	rd := dst.next("redeploy", "PROVISIONED_OK")
	if rd.Params["VAR_NC_IMAGE"] != "nextcloud:28-apache" || rd.Params["TENANT_ID"] != tid || rd.Params["DISPLAY_NAME"] != "Initech" {
		t.Fatalf("redeploy params: %v", rd.Params)
	}
	imgLines := func(nc, ncd string) string {
		return "CM:img=NC_IMAGE|" + nc + "|" + ncd + "\nCM:img=OO_IMAGE|ghcr.io/euro-office/documentserver:latest|" + dg("b") +
			"\nCM:img=DB_IMAGE|mariadb:10.11|" + dg("c") + "\nCM:manifest=1\n"
	}
	dst.reply(rd, true, "PROVISIONED_OK\n"+imgLines("nextcloud:28-apache", dg("a"))+"CM:post_install=ok\n")
	waitFor("digests recorded", func() bool {
		_, d := image(tid, "NC_IMAGE")
		return d == dg("a") && tenant(tid)["manifest_at"] != nil
	})
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/action", obj{"action": "redeploy"}, 202)
	rd = dst.next("pinned redeploy", "PROVISIONED_OK")
	if rd.Params["VAR_NC_IMAGE"] != "nextcloud:28-apache@"+dg("a") || rd.Params["VAR_OO_IMAGE"] != "ghcr.io/euro-office/documentserver:latest@"+dg("b") {
		t.Fatalf("redeploy must pin digests: %v", rd.Params)
	}
	dst.reply(rd, true, "PROVISIONED_OK\n"+imgLines("nextcloud:28-apache", dg("a"))+"CM:post_install=ok\n")
	waitFor("running", func() bool { return tenant(tid)["status"] == "running" })

	// --- upgrade: to the template's images, one Nextcloud major at a time ---
	setNC := func(img string) {
		t.Helper()
		for _, x := range alpha.get(t, "/api/v1/cloud/templates", 200)["templates"].([]any) {
			tpl := x.(map[string]any)
			if tpl["builtin_key"] != "nextcloud-eurooffice" {
				continue
			}
			for _, v := range tpl["variables"].([]any) {
				if v := v.(map[string]any); v["key"] == "NC_IMAGE" {
					v["default"] = img
				}
			}
			def := obj{}
			for _, k := range []string{"slug", "name", "description", "compose", "pre_start", "post_install",
				"pre_backup", "post_backup", "backup_excludes", "freeze_first", "variables", "ports", "data_dirs"} {
				def[k] = tpl[k]
			}
			alpha.req(t, "PUT", "/api/v1/cloud/templates/"+tpl["id"].(string), def, 200)
		}
	}
	setNC("nextcloud:30-apache")
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/action", obj{"action": "upgrade"}, 409)
	setNC("nextcloud:29-apache")
	// Template changes alone don't touch the tenant: a redeploy keeps 28.
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/action", obj{"action": "redeploy"}, 202)
	rd = dst.next("redeploy after settings change", "PROVISIONED_OK")
	if rd.Params["VAR_NC_IMAGE"] != "nextcloud:28-apache@"+dg("a") {
		t.Fatalf("a redeploy must keep the pinned image: %v", rd.Params["VAR_NC_IMAGE"])
	}
	dst.reply(rd, true, "PROVISIONED_OK\n"+imgLines("nextcloud:28-apache", dg("a"))+"CM:post_install=ok\n")
	waitFor("running", func() bool { return tenant(tid)["status"] == "running" })
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/action", obj{"action": "upgrade"}, 202)
	up := dst.next("upgrade", "PROVISIONED_OK")
	if up.Params["VAR_NC_IMAGE"] != "nextcloud:29-apache" {
		t.Fatalf("upgrade must pull the template's tag unpinned: %v", up.Params["VAR_NC_IMAGE"])
	}
	dst.reply(up, true, "PROVISIONED_OK\n"+imgLines("nextcloud:29-apache", dg("e"))+"CM:post_install=ok\n")
	waitFor("upgraded", func() bool {
		ref, d := image(tid, "NC_IMAGE")
		return ref == "nextcloud:29-apache" && d == dg("e") && tenant(tid)["status"] == "running"
	})
	// A failed upgrade leaves the record on the old images.
	setNC("nextcloud:30-apache")
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/action", obj{"action": "upgrade"}, 202)
	up = dst.next("failed upgrade", "PROVISIONED_OK")
	dst.reply(up, false, imgLines("nextcloud:30-apache", dg("f"))+"ERROR: docker compose up failed\n")
	waitFor("upgrade failed", func() bool { return tenant(tid)["status"] == "error" })
	if ref, _ := image(tid, "NC_IMAGE"); ref != "nextcloud:29-apache" {
		t.Fatalf("failed upgrade changed the pinned image: %v", ref)
	}
	setNC("nextcloud:28-apache")
	alpha.post(t, "/api/v1/cloud/tenants/"+tid+"/action", obj{"action": "redeploy"}, 202)
	rd = dst.next("redeploy after failed upgrade", "PROVISIONED_OK")
	dst.reply(rd, true, "PROVISIONED_OK\n"+imgLines("nextcloud:29-apache", dg("e"))+"CM:post_install=ok\n")
	waitFor("running again", func() bool { return tenant(tid)["status"] == "running" })

	// --- isolation ---
	beta.get(t, "/api/v1/cloud/migrations/"+migID, 404)
	if n := len(beta.get(t, "/api/v1/cloud/migrations", 200)["migrations"].([]any)); n != 0 {
		t.Fatalf("beta sees %d migrations", n)
	}
	beta.post(t, "/api/v1/cloud/migrations", obj{"tenant_ids": []string{tid}, "target_server_id": srcID, "mode": "move"}, 404)

	// --- scheduled backups: the worker queues one when the policy is due ---
	if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE cloud_backup_policies SET interval_hours = 1, run_at_hour = NULL WHERE id = $1`, polID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE cloud_backups SET started_at = now() - interval '2 hours'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wk := worker.New(appStore, slog.New(slog.NewTextHandler(io.Discard, nil)), gw)
	wk.Box = box
	wk.Tick(ctx)
	for {
		c := dst.next("scheduled backup", "")
		if strings.Contains(c.Body, "BACKUP_OK") {
			dst.reply(c, true, "CM:snapshot=abc\nBACKUP_OK\n")
			break
		}
		dst.reply(c, true, "HEALTH_OK\n") // health sweep from the same tick
	}
	// The same tick back-fills the manifest of the stopped copy on src.
	mf := src.next("manifest back-fill", "MANIFEST_OK")
	if mf.Params["TENANT_ID"] != copyID || mf.Params["NAME"] != "initech-dr" {
		t.Fatalf("manifest params: %v", mf.Params)
	}
	src.reply(mf, true, "CM:img=NC_IMAGE|nextcloud:27-apache|"+"sha256:"+strings.Repeat("9", 64)+
		"\nCM:img=OO_IMAGE|oo:1|\nCM:img=DB_IMAGE|mariadb:10.6|\nCM:manifest=1\nMANIFEST_OK\n")
	waitFor("back-filled", func() bool {
		c := tenant(copyID)
		ref, _ := image(copyID, "NC_IMAGE")
		return c["manifest_at"] != nil && ref == "nextcloud:27-apache"
	})

	// The tenant's backup list says when the next scheduled run is: an
	// hourly policy that just ran is next due in about an hour.
	waitFor("scheduled backup applied", func() bool {
		bs := alpha.get(t, "/api/v1/cloud/tenants/"+tid+"/backups", 200)["backups"].([]any)
		return len(bs) > 0 && bs[0].(map[string]any)["status"] == "succeeded"
	})
	sched := alpha.get(t, "/api/v1/cloud/tenants/"+tid+"/backups", 200)["schedule"].(map[string]any)
	if next, err := time.Parse(time.RFC3339Nano, fmt.Sprint(sched["next_at"])); err != nil ||
		next.Before(time.Now().Add(50*time.Minute)) || next.After(time.Now().Add(61*time.Minute)) || sched["waiting"] != nil {
		t.Fatalf("schedule after a run = %v", sched)
	}
	// A manual backup since then doesn't move the schedule.
	if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO cloud_backups (tenant_id, cloud_tenant_id, tenant_name, kind, trigger, status, started_at, finished_at)
			SELECT tenant_id, id, name, 'backup', 'manual', 'succeeded', now() + interval '10 minutes', now() FROM cloud_tenants WHERE id = $1`, tid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sched2 := alpha.get(t, "/api/v1/cloud/tenants/"+tid+"/backups", 200)["schedule"].(map[string]any)
	if sched2["next_at"] != sched["next_at"] {
		t.Fatalf("a manual backup moved the schedule: %v -> %v", sched["next_at"], sched2["next_at"])
	}

	// A scheduled backup that can't even be queued (here: destination
	// secrets that no longer open) shows up as a failed run, once per
	// interval, instead of only in the server log.
	var sealed []byte
	if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT secrets_sealed FROM cloud_backup_destinations WHERE id = $1`, destID).Scan(&sealed); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE cloud_backup_destinations SET secrets_sealed = '\x00' WHERE id = $1`, destID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE cloud_backups SET started_at = now() - interval '2 hours'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	failedRuns := func() int {
		n := 0
		for _, x := range alpha.get(t, "/api/v1/cloud/tenants/"+tid+"/backups", 200)["backups"].([]any) {
			if b := x.(map[string]any); b["status"] == "failed" && strings.HasPrefix(fmt.Sprint(b["error"]), "could not start the backup") {
				n++
			}
		}
		return n
	}
	wk.Tick(ctx)
	if n := failedRuns(); n != 1 {
		t.Fatalf("want 1 failed scheduled run, got %d", n)
	}
	wk.Tick(ctx)
	if n := failedRuns(); n != 1 {
		t.Fatalf("a failed start must wait for the interval, got %d failed runs", n)
	}
	if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE cloud_backup_destinations SET secrets_sealed = $2 WHERE id = $1`, destID, sealed)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// --- the host is decommissioned and added back: discover + reattach/import ---
	alpha.post(t, "/api/v1/devices/"+src.deviceID+"/decommission", nil, 200)
	src2 := newFakeCloudAgent(t, ctx, baseURL, alpha, siteID, "src-box-again")
	src2.waitDone = waitDone
	src2ID := alpha.post(t, "/api/v1/cloud/servers", obj{"device_id": src2.deviceID, "name": "src-again",
		"public_host": "src.example.test", "data_root": "/srv/a"}, 201)["id"].(string)
	src2.reply(src2.next("probe", "PROBE_OK"), true, "PROBE_OK\n")
	disc := src2.next("discover", "DISCOVER_OK")
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	manifest := func(id, name string, nc int) string {
		return b64(fmt.Sprintf(`{"format":1,"tenant_id":%q,"name":%q,"display_name":"Found %s","admin_email":"a@found.test",`+
			`"nextcloud_image":"nextcloud:28-apache","nextcloud_digest":"sha256:%s","onlyoffice_image":"oo:1","onlyoffice_digest":"",`+
			`"db_image":"mariadb:10.11","db_digest":"","nextcloud_port":%d,"onlyoffice_port":%d,"db_port":%d,`+
			`"max_users":25,"storage_gb":10,"backup_policy_id":"","updated_at":"2026-12-01T00:00:00Z"}`,
			id, name, name, strings.Repeat("1", 64), nc, nc+100, nc+5000))
	}
	orphanID := "7a7a7a7a-1111-4222-8333-944445555666"
	// Stacks from before templates: secrets/db_password, db_root_password,
	// nc_admin_password and the JWT in .env.
	secretLines := func(folder, db, admin, jwt string) string {
		return "CM:stack_secret=" + folder + "|DB_PASSWORD|" + b64(db) + "\n" +
			"CM:stack_secret=" + folder + "|DB_ROOT_PASSWORD|" + b64(db+"root") + "\n" +
			"CM:stack_secret=" + folder + "|NC_ADMIN_PASSWORD|" + b64(admin) + "\n" +
			"CM:stack_secret=" + folder + "|OO_JWT_SECRET|" + b64(jwt) + "\n"
	}
	src2.reply(disc, true,
		"CM:stack=initech-dr|0|"+manifest(copyID, "initech-dr", 8100)+"\n"+
			secretLines("initech-dr", "dr-db-pw", "dr-admin", "dr-jwt")+
			"CM:stack=orphan-co|1|"+manifest(orphanID, "orphan-co", 8150)+"\n"+
			secretLines("orphan-co", "orphan-db-pw", "orphan-admin", "orphan-jwt")+
			"CM:stack=initech|1|"+manifest("8b8b8b8b-1111-4222-8333-944445555666", "initech", 8160)+"\n"+
			secretLines("initech", "x", "y", "z")+
			"CM:stack_legacy=ancient\nDISCOVER_OK\n")
	var discID string
	waitFor("discovery applied", func() bool {
		ts := alpha.get(t, "/api/v1/cloud/servers/"+src2ID+"/tasks", 200)["tasks"].([]any)
		for _, x := range ts {
			x := x.(map[string]any)
			if x["action"] == "discover" && x["applied"] == true {
				discID = x["id"].(string)
				return true
			}
		}
		return false
	})
	dt := alpha.get(t, "/api/v1/cloud/tasks/"+discID, 200)
	if raw, _ := json.Marshal(dt); strings.Contains(string(raw), "orphan-db-pw") || strings.Contains(string(raw), b64("orphan-db-pw")) ||
		strings.Contains(string(raw), `"sealed"`) {
		t.Fatalf("discovery leaks secrets through the API: %s", raw)
	}
	statuses := map[string]string{}
	for _, x := range dt["result"].(map[string]any)["stacks"].([]any) {
		x := x.(map[string]any)
		statuses[x["folder"].(string)] = x["status"].(string)
	}
	if statuses["initech-dr"] != "reattach" || statuses["orphan-co"] != "importable" || statuses["initech"] != "conflict" {
		t.Fatalf("stack statuses: %v", statuses)
	}
	res := alpha.post(t, "/api/v1/cloud/servers/"+src2ID+"/import", obj{"task_id": discID,
		"folders": []string{"initech-dr", "orphan-co", "initech"}}, 200)["results"].(map[string]any)
	if res["initech-dr"] != "reattached" || res["orphan-co"] != "imported" || res["initech"] == "imported" {
		t.Fatalf("import results: %v", res)
	}
	re := tenant(copyID)
	if re["server_id"] != src2ID || re["data_path"] != "/srv/a/initech-dr" || re["status"] != "stopped" {
		t.Fatalf("reattached tenant: %v", re)
	}
	orphan := tenant(orphanID)
	if orphan["name"] != "orphan-co" || orphan["display_name"] != "Found orphan-co" || orphan["status"] != "running" ||
		orphan["ports"].([]any)[0].(map[string]any)["port"] != float64(8150) || orphan["template_name"] != "Nextcloud + Euro-Office" {
		t.Fatalf("imported tenant: %v", orphan)
	}
	// Its secrets came from disk: a redeploy delivers them.
	alpha.post(t, "/api/v1/cloud/tenants/"+orphanID+"/action", obj{"action": "redeploy"}, 202)
	or := src2.next("imported redeploy", "PROVISIONED_OK")
	if or.Params["SECRET_DB_PASSWORD"] != "orphan-db-pw" || or.Params["SECRET_JWT_SECRET"] != "orphan-jwt" ||
		or.Params["SECRET_ADMIN_PASSWORD"] != "orphan-admin" || or.Params["SECRET_DB_ROOT_PASSWORD"] != "orphan-db-pwroot" ||
		or.Params["VAR_NC_IMAGE"] != "nextcloud:28-apache@sha256:"+strings.Repeat("1", 64) {
		t.Fatalf("imported tenant redeploy params: %v", or.Params)
	}
	src2.reply(or, true, "PROVISIONED_OK\nCM:post_install=ok\n")
	// The stored discovery output holds no secrets.
	if err := appStore.WithTenant(ctx, mustTenantOf(t, alpha), func(tx pgx.Tx) error {
		var out string
		if err := tx.QueryRow(ctx, `SELECT output FROM job_outputs WHERE job_id = $1`, discID).Scan(&out); err != nil {
			return err
		}
		if strings.Contains(out, "stack_secret") || strings.Contains(out, b64("orphan-db-pw")) {
			return fmt.Errorf("discovery output still holds secrets")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Read again, the discovery reflects the import.
	statuses = map[string]string{}
	for _, x := range alpha.get(t, "/api/v1/cloud/tasks/"+discID, 200)["result"].(map[string]any)["stacks"].([]any) {
		x := x.(map[string]any)
		statuses[x["folder"].(string)] = x["status"].(string)
	}
	if statuses["initech-dr"] != "known" || statuses["orphan-co"] != "known" {
		t.Fatalf("statuses after import: %v", statuses)
	}
	// Importing twice is refused per stack.
	res = alpha.post(t, "/api/v1/cloud/servers/"+src2ID+"/import", obj{"task_id": discID, "folders": []string{"orphan-co"}}, 200)["results"].(map[string]any)
	if res["orphan-co"] == "imported" {
		t.Fatal("a stack was imported twice")
	}
	beta.post(t, "/api/v1/cloud/servers/"+src2ID+"/import", obj{"task_id": discID, "folders": []string{"orphan-co"}}, 404)
}

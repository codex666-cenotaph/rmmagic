package cloud

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func TestParseOutput(t *testing.T) {
	out := "noise\nCM:cpu_cores=8\nCM:dir=a=b\nCM:=bad\nCM:dir=c\nERROR: x\n"
	kvs := ParseOutput(out)
	if v, _ := firstValue(kvs, "cpu_cores"); v != "8" {
		t.Fatalf("cpu_cores = %q", v)
	}
	dirs := allValues(kvs, "dir")
	if len(dirs) != 2 || dirs[0] != "a=b" || dirs[1] != "c" {
		t.Fatalf("dirs = %v", dirs)
	}
}

func TestParseHTTPCheck(t *testing.T) {
	ok, ms := parseHTTPCheck("200 0.0123")
	if !ok || ms == nil || *ms != 12.3 {
		t.Fatalf("got %v %v", ok, ms)
	}
	if ok, ms := parseHTTPCheck("000 0"); ok || ms != nil {
		t.Fatalf("unreachable parsed as %v %v", ok, ms)
	}
	if ok, _ := parseHTTPCheck("503 0.2"); ok {
		t.Fatal("503 must not be reachable-healthy")
	}
}

func TestValidDataRoot(t *testing.T) {
	for p, want := range map[string]bool{
		"/opt/cloudmanager/tenants": true,
		"/srv":                      true,
		"/":                         false,
		"relative":                  false,
		"/opt/../etc":               false,
		"/opt/x y":                  false,
		"/opt/$(id)":                false,
		"/opt/a:b":                  false,
	} {
		if got := ValidDataRoot(p); got != want {
			t.Errorf("ValidDataRoot(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestRedactParams(t *testing.T) {
	raw := json.RawMessage(`{"NAME":"acme","SECRET_DB_PASSWORD":"hunter2"}`)
	got := string(RedactParams(raw))
	if strings.Contains(got, "hunter2") || !strings.Contains(got, "acme") {
		t.Fatalf("redacted = %s", got)
	}
}

func TestScriptsAssemble(t *testing.T) {
	for action := range actions {
		body, err := Script(action)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		if !strings.Contains(body, "safe_tenant_path()") {
			t.Fatalf("%s: prelude missing", action)
		}
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(body)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: syntax: %v\n%s", action, err, out)
		}
	}
}

// runScript runs an action's script with the given RMM_PARAM_* values,
// the way the agent does.
func runScript(t *testing.T, action string, params map[string]string) (string, error) {
	t.Helper()
	body, err := Script(action)
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "task.sh")
	if err := os.WriteFile(f, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", f)
	cmd.Env = os.Environ()
	for k, v := range params {
		cmd.Env = append(cmd.Env, "RMM_PARAM_"+k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestBrowseScript(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"b", "a", "c d"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runScript(t, ActionBrowse, map[string]string{"PATH": dir})
	if err != nil {
		t.Fatalf("browse: %v\n%s", err, out)
	}
	kvs := ParseOutput(out)
	dirs := allValues(kvs, "dir")
	if strings.Join(dirs, ",") != "a,b,c d" {
		t.Fatalf("dirs = %v\n%s", dirs, out)
	}
	if v, _ := firstValue(kvs, "exists"); v != "1" {
		t.Fatalf("exists = %q", v)
	}
}

func TestProbeScript(t *testing.T) {
	out, err := runScript(t, ActionProbe, map[string]string{"DATA_ROOT": "/nonexistent/cloud/tenants"})
	if err != nil {
		t.Fatalf("probe: %v\n%s", err, out)
	}
	kvs := ParseOutput(out)
	for _, k := range []string{"cpu_cores", "ram_kb", "disk_total_kb", "kernel"} {
		if v, ok := firstValue(kvs, k); !ok || v == "" {
			t.Errorf("probe missing %s\n%s", k, out)
		}
	}
}

func TestDeprovisionRefusesUnsafePaths(t *testing.T) {
	victim := t.TempDir()
	keep := filepath.Join(victim, "keep")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, path string }{
		{"acme", "/"},
		{"acme", victim},              // basename mismatch
		{"acme", victim + "/../acme"}, // traversal
		{"tmp", "/tmp"},               // too shallow
	} {
		out, err := runScript(t, ActionDeprovision, map[string]string{"NAME": tc.name, "DATA_PATH": tc.path})
		if err == nil || strings.Contains(out, "DEPROVISIONED_OK") {
			t.Fatalf("deprovision of %q/%q was not refused:\n%s", tc.name, tc.path, out)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("unsafe deprovision deleted files: %v", err)
	}

	// The real thing: a tenant dir under a data root is removed.
	td := filepath.Join(victim, "acme")
	if err := os.MkdirAll(filepath.Join(td, "db-data"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runScript(t, ActionDeprovision, map[string]string{"NAME": "acme", "DATA_PATH": td})
	if err != nil || !strings.Contains(out, "DEPROVISIONED_OK") {
		t.Fatalf("deprovision failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(td); !os.IsNotExist(err) {
		t.Fatalf("tenant dir still present: %v", err)
	}
}

func TestCleanupKeepsLiveStacks(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tenants")
	for _, n := range []string{"live", "orphan"} {
		if err := os.MkdirAll(filepath.Join(root, n), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, n, "docker-compose.yml"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Not one of our stacks: no compose file, never touched.
	if err := os.MkdirAll(filepath.Join(root, "foreign"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Fake docker so the test doesn't need a daemon.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	out, err := runScript(t, ActionCleanup, map[string]string{"DATA_ROOT": root, "KEEP": "live"})
	if err != nil {
		t.Fatalf("cleanup: %v\n%s", err, out)
	}
	if got := allValues(ParseOutput(out), "removed"); len(got) != 1 || got[0] != "orphan" {
		t.Fatalf("removed = %v\n%s", got, out)
	}
	for n, want := range map[string]bool{"live": true, "orphan": false, "foreign": true} {
		_, err := os.Stat(filepath.Join(root, n))
		if (err == nil) != want {
			t.Errorf("%s exists=%v, want %v", n, err == nil, want)
		}
	}
}

// TestSandboxEscape: when /usr isn't writable (old hardened agent unit),
// the prelude re-runs the task via systemd-run with its parameters carried
// in the piped script, and the task's output/exit code come back.
func TestSandboxEscape(t *testing.T) {
	bin := t.TempDir()
	// Fake systemd-run: skip its options, run the command with a clean
	// environment (a transient unit doesn't inherit the caller's env).
	fake := `#!/bin/bash
while [ $# -gt 0 ]; do
  case "$1" in -p) shift 2 ;; -*) shift ;; *) break ;; esac
done
echo "ESCAPED" >&2
exec env -i PATH="$PATH" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "systemd-run"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	// The escape only applies to root tasks; pretend to be root so this
	// runs on unprivileged CI too.
	if err := os.WriteFile(filepath.Join(bin, "id"), []byte("#!/bin/sh\necho 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	// Force the read-only probe to fail.
	t.Setenv("CM_RW_PROBE", "/nonexistent-dir/probe")

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "x y"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runScript(t, ActionBrowse, map[string]string{"PATH": dir})
	if err != nil {
		t.Fatalf("browse: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ESCAPED") || !strings.Contains(out, "outside the sandbox") {
		t.Fatalf("task did not escape the sandbox:\n%s", out)
	}
	if dirs := allValues(ParseOutput(out), "dir"); len(dirs) != 1 || dirs[0] != "x y" {
		t.Fatalf("parameters lost in the escape: dirs=%v\n%s", dirs, out)
	}

	// Exit codes survive the escape.
	out, err = runScript(t, ActionDeprovision, map[string]string{"NAME": "acme", "DATA_PATH": "/"})
	if err == nil || !strings.Contains(out, "refusing unsafe tenant path") {
		t.Fatalf("failure not propagated: %v\n%s", err, out)
	}
}

// TestProvisionTrustedDomains runs provision.sh against a fake docker and
// checks Nextcloud trusts the public host and the server's own addresses.
func TestProvisionTrustedDomains(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "docker.log")
	fake := `#!/bin/bash
echo "$*" >> "` + log + `"
case "$*" in
  *"occ status --output=json"*) echo '{"installed":true}' ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("CM_RW_PROBE", filepath.Join(t.TempDir(), "probe")) // not sandboxed

	path := filepath.Join(t.TempDir(), "acme")
	out, err := runScript(t, ActionProvision, map[string]string{
		"NAME": "acme", "DATA_PATH": path, "PUBLIC_HOST": "cloud01.example.nl",
		"NC_PORT": "8100", "OO_PORT": "8200", "DB_PORT": "13306",
		"NC_IMAGE": "nextcloud:28-apache", "OO_IMAGE": "oo", "DB_IMAGE": "mariadb:10.11",
		"ADMIN_EMAIL": "a@b.nl", "SECRET_DB_PASSWORD": "dbpw", "SECRET_ADMIN_PASSWORD": "adminpw",
		"SECRET_JWT_SECRET": "jwt",
	})
	if err != nil || !strings.Contains(out, "POST_INSTALL_OK") || !strings.Contains(out, "CM:post_install=ok") {
		t.Fatalf("provision: %v\n%s", err, out)
	}
	calls, _ := os.ReadFile(log)
	host, _ := os.Hostname()
	for _, want := range []string{
		"config:system:delete trusted_domains",
		"trusted_domains 0 --value=localhost",
		"trusted_domains 2 --value=cloud01.example.nl",
		"--value=" + host,
		"--value=nextcloud",
		"DocumentServerUrl --value=http://cloud01.example.nl:8200/",
		"DocumentServerInternalUrl --value=http://onlyoffice/",
		"StorageUrl --value=http://nextcloud/",
	} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("missing occ call %q\n%s", want, calls)
		}
	}
	compose, _ := os.ReadFile(filepath.Join(path, "docker-compose.yml"))
	if !strings.Contains(string(compose), `ALLOW_PRIVATE_IP_ADDRESS: "true"`) {
		t.Error("document server must accept private IPs to fetch files from Nextcloud")
	}
	if strings.Contains(string(calls), "adminpw") {
		t.Error("admin password reached a docker command line")
	}
}

func TestBackupDue(t *testing.T) {
	two := 2
	daily := store.BackupPolicy{IntervalHours: 24, RunAtHour: &two}
	at := func(h, m int) time.Time { return time.Date(2026, 11, 30, h, m, 0, 0, time.UTC) }
	ago := func(d time.Duration) *time.Time { v := at(2, 5).Add(-d); return &v }
	if !BackupDue(daily, nil, at(2, 5)) {
		t.Fatal("never backed up, in the window: due")
	}
	if BackupDue(daily, nil, at(3, 5)) {
		t.Fatal("outside the run hour: not due")
	}
	if !BackupDue(daily, ago(23*time.Hour+50*time.Minute), at(2, 5)) {
		t.Fatal("yesterday's run started a bit later: still due today")
	}
	if BackupDue(daily, ago(30*time.Minute), at(2, 5)) {
		t.Fatal("ran this hour already: not due")
	}
	hourly := store.BackupPolicy{IntervalHours: 6}
	if BackupDue(hourly, ago(5*time.Hour), at(2, 5)) || !BackupDue(hourly, ago(6*time.Hour), at(2, 5)) {
		t.Fatal("6-hourly interval misjudged")
	}
}

func TestDestinations(t *testing.T) {
	c := DestConfig{Path: "/mnt/backups/", Host: "ignored"}
	if msg := ValidateDest(DestLocal, &c); msg != "" || c.Path != "/mnt/backups" || c.Host != "" {
		t.Fatalf("local: %q %+v", msg, c)
	}
	c = DestConfig{Host: "nas.example.test", User: "rmm", Path: "/srv/restic"}
	if msg := ValidateDest(DestSFTP, &c); msg != "" || c.Port != 22 {
		t.Fatalf("sftp: %q %+v", msg, c)
	}
	if got := repoFor(DestSFTP, c, "acme-1234abcd"); got != "sftp:rmm@nas.example.test:/srv/restic/acme-1234abcd" {
		t.Fatalf("sftp repo = %q", got)
	}
	c = DestConfig{Bucket: "rmm-backups", Prefix: "/cloud/", Region: "eu-central-1"}
	if msg := ValidateDest(DestS3, &c); msg != "" {
		t.Fatalf("s3: %q", msg)
	}
	if got := repoFor(DestS3, c, "acme-1234abcd"); got != "s3:https://s3.amazonaws.com/rmm-backups/cloud/acme-1234abcd" {
		t.Fatalf("s3 repo = %q", got)
	}
	for _, bad := range []struct {
		kind string
		c    DestConfig
	}{
		{DestLocal, DestConfig{Path: "/mnt/../etc"}},
		{DestSFTP, DestConfig{Host: "h;rm", User: "rmm", Path: "/x"}},
		{DestSFTP, DestConfig{Host: "h", User: "-oProxyCommand=x", Path: "/x"}},
		{DestS3, DestConfig{Bucket: "B@d"}},
		{DestS3, DestConfig{Bucket: "ok-bucket", Prefix: "a/../b"}},
		{"ftp", DestConfig{}},
	} {
		c := bad.c
		if ValidateDest(bad.kind, &c) == "" {
			t.Errorf("accepted %s %+v", bad.kind, bad.c)
		}
	}
}

func TestSSHKeys(t *testing.T) {
	priv, pub, err := NewSSHKey()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(priv, "OPENSSH PRIVATE KEY") || !strings.HasPrefix(pub, "ssh-ed25519 ") {
		t.Fatalf("key pair: %q / %q", priv[:40], pub)
	}
	derived, err := PublicKeyOf(priv)
	if err != nil || derived != pub {
		t.Fatalf("PublicKeyOf = %q, %v; want %q", derived, err, pub)
	}
	if _, err := PublicKeyOf("not a key"); err == nil {
		t.Fatal("garbage accepted as a key")
	}
	if !validHostKey(pub) || validHostKey("ssh-rsa AAAA") || validHostKey(pub+" x") {
		t.Fatal("validHostKey")
	}
}

// Revoke only purges a folder this migration created (marker matches).
func TestMigrateRevokeScript(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "acme")
	if err := os.MkdirAll(filepath.Join(p, "nextcloud-data"), 0o755); err != nil {
		t.Fatal(err)
	}
	const id = "0b6e2f3a-1111-4222-8333-944445555666"
	params := map[string]string{"NAME": "acme", "DATA_PATH": p, "MIGRATION_ID": id, "PURGE": "1"}
	if err := os.WriteFile(filepath.Join(p, ".rmmagic-migration"), []byte("other-migration"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runScript(t, ActionMigrateRevoke, params)
	if err != nil || !strings.Contains(out, "Leaving") {
		t.Fatalf("foreign folder: %v\n%s", err, out)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("a folder of another migration was removed")
	}
	if err := os.WriteFile(filepath.Join(p, ".rmmagic-migration"), []byte(id), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runScript(t, ActionMigrateRevoke, params)
	if err != nil || !strings.Contains(out, "REVOKE_OK") {
		t.Fatalf("revoke: %v\n%s", err, out)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("partial copy not purged")
	}
	params["MIGRATION_ID"] = "../../etc"
	if out, err := runScript(t, ActionMigrateRevoke, params); err == nil {
		t.Fatalf("bad migration id accepted:\n%s", out)
	}
}

// Transfer scripts refuse parameters that could become ssh options or
// break out of the authorized_keys line.
func TestMigrationScriptsRefuseBadInput(t *testing.T) {
	out, err := runScript(t, ActionMigrateSync, map[string]string{"NAME": "acme", "DATA_PATH": "/srv/x/acme",
		"MODE": "live", "TARGET_PATH": "/srv/b/acme", "TARGET_HOSTS": "10.0.0.5 -oProxyCommand=id", "TARGET_PORT": "22"})
	if err == nil || !strings.Contains(out, "bad target host") {
		t.Fatalf("option-like target host accepted:\n%s", out)
	}
	out, err = runScript(t, ActionMigratePrepare, map[string]string{"NAME": "acme", "DATA_PATH": "/srv/x/acme",
		"MIGRATION_ID": "0b6e2f3a-1111-4222-8333-944445555666", "AUTH_KEY": "ssh-ed25519 AAAA\" evil"})
	if err == nil || !strings.Contains(out, "bad transfer key") {
		t.Fatalf("bad transfer key accepted:\n%s", out)
	}
}

// Clean up removes orphan stacks and partial copies of ended migrations,
// and keeps tenants, in-flight copies and anything that isn't ours.
func TestCleanupScript(t *testing.T) {
	root := t.TempDir()
	mk := func(name string, files map[string]string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
		for f, c := range files {
			if err := os.WriteFile(filepath.Join(root, name, f), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	const live, ended = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	mk("tenant", map[string]string{"docker-compose.yml": "x"})
	mk("orphan", map[string]string{"docker-compose.yml": "x"})
	mk("inflight", map[string]string{".rmmagic-migration": live, "docker-compose.yml": "x"})
	mk("partial", map[string]string{".rmmagic-migration": ended})
	mk("foreign", map[string]string{"data": "x"})
	bin := t.TempDir() // fake docker
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	out, err := runScript(t, ActionCleanup, map[string]string{
		"DATA_ROOT": root, "KEEP": "tenant", "ACTIVE_MIGRATIONS": live})
	if err != nil {
		t.Fatalf("cleanup: %v\n%s", err, out)
	}
	removed := allValues(ParseOutput(out), "removed")
	if strings.Join(removed, ",") != "orphan,partial" {
		t.Fatalf("removed %v\n%s", removed, out)
	}
	for _, keep := range []string{"tenant", "inflight", "foreign"} {
		if _, err := os.Stat(filepath.Join(root, keep)); err != nil {
			t.Fatalf("%s was removed", keep)
		}
	}
}

// fakeDocker puts a docker stub first on PATH: compose commands succeed,
// 'occ status' reports installed, images resolve to a fixed digest.
func fakeDocker(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	stub := `#!/bin/sh
case "$*" in
  "image inspect"*) echo "$4@sha256:` + strings.Repeat("ab", 32) + `"; exit 0 ;;
  *"occ status"*) echo '{"installed":true}'; exit 0 ;;
  "compose ps"*) [ -f .running ] && echo id; exit 0 ;;
  "compose up"*|"compose start"*) touch .running; exit 0 ;;
  "compose stop"*|"compose down"*) rm -f .running; exit 0 ;;
  inspect*) echo healthy; exit 0 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return bin
}

func TestProvisionWritesManifest(t *testing.T) {
	fakeDocker(t)
	root := t.TempDir()
	p := filepath.Join(root, "acme")
	params := map[string]string{
		"NAME": "acme", "DATA_PATH": p, "PUBLIC_HOST": "cloud.test", "NC_PORT": "8100", "OO_PORT": "8200", "DB_PORT": "13306",
		"NC_IMAGE": "nextcloud:28-apache", "OO_IMAGE": "ghcr.io/euro-office/documentserver:latest",
		"DB_IMAGE":    "mariadb:10.11@sha256:" + strings.Repeat("cd", 32),
		"ADMIN_EMAIL": "admin@acme.test", "TENANT_ID": "0b6e2f3a-1111-4222-8333-944445555666",
		"DISPLAY_NAME": `Acme "Corp" \ Co`, "MAX_USERS": "50", "STORAGE_GB": "100",
		"SECRET_DB_PASSWORD": "dbpw", "SECRET_ADMIN_PASSWORD": "adminpw", "SECRET_JWT_SECRET": "jwt",
	}
	out, err := runScript(t, ActionProvision, params)
	if err != nil {
		t.Fatalf("provision: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(p, "rmmagic-tenant.json"))
	if err != nil {
		t.Fatalf("no manifest: %v\n%s", err, out)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("manifest is not valid JSON: %v\n%s", err, raw)
	}
	if m.DisplayName != `Acme "Corp" \ Co` || m.NextcloudImage != "nextcloud:28-apache" ||
		m.NextcloudDigest != "sha256:"+strings.Repeat("ab", 32) || m.DBImage != "mariadb:10.11" ||
		m.DBDigest != "sha256:"+strings.Repeat("cd", 32) || m.NextcloudPort != 8100 || m.Format != 1 {
		t.Fatalf("manifest = %+v", m)
	}
	im, ok := reportedImages(ParseOutput(out))
	if !ok || im.DB != "mariadb:10.11" || im.DBDigest == nil || *im.DBDigest != "sha256:"+strings.Repeat("cd", 32) {
		t.Fatalf("reported images = %+v %v", im, ok)
	}
	env, _ := os.ReadFile(filepath.Join(p, ".env"))
	if !strings.Contains(string(env), "DB_IMAGE=mariadb:10.11@sha256:") {
		t.Fatalf(".env must deploy the pinned digest:\n%s", env)
	}

	// The back-fill reads what is deployed (.env), not its parameters.
	_ = os.Remove(filepath.Join(p, "rmmagic-tenant.json"))
	params["NC_IMAGE"] = "nextcloud:99"
	out, err = runScript(t, ActionManifest, params)
	if err != nil {
		t.Fatalf("manifest: %v\n%s", err, out)
	}
	if v, _ := firstValue(ParseOutput(out), "img_nextcloud"); !strings.HasPrefix(v, "nextcloud:28-apache|sha256:") {
		t.Fatalf("back-fill must report the deployed image, got %q", v)
	}

	// Discovery finds it with its secrets; a stack without manifest is legacy.
	if err := os.MkdirAll(filepath.Join(root, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(root, "old", "docker-compose.yml"), []byte("x"), 0o644)
	out, err = runScript(t, ActionDiscover, map[string]string{"DATA_ROOT": root})
	if err != nil {
		t.Fatalf("discover: %v\n%s", err, out)
	}
	kvs := ParseOutput(out)
	if l := allValues(kvs, "stack_legacy"); len(l) != 1 || l[0] != "old" {
		t.Fatalf("legacy = %v", l)
	}
	st := allValues(kvs, "stack")
	sec := allValues(kvs, "stack_secret")
	if len(st) != 1 || !strings.HasPrefix(st[0], "acme|1|") || len(sec) != 1 {
		t.Fatalf("stacks = %v / %v\n%s", st, sec, out)
	}
	f := strings.Split(sec[0], "|")
	if b, _ := base64.StdEncoding.DecodeString(f[1]); string(b) != "dbpw" {
		t.Fatalf("db password = %q", b)
	}
	if b, _ := base64.StdEncoding.DecodeString(f[3]); string(b) != "jwt" {
		t.Fatalf("jwt = %q", b)
	}
	if strings.Count(stripLines(out, "CM:stack_secret="), "stack_secret") != 0 {
		t.Fatal("stripLines left the secrets in")
	}

	// A restore deploys what the restored manifest says, not the parameters.
	params["USE_MANIFEST_IMAGES"] = "1"
	params["NC_IMAGE"] = "nextcloud:29-apache"
	out, err = runScript(t, ActionProvision, params)
	if err != nil {
		t.Fatalf("redeploy: %v\n%s", err, out)
	}
	env, _ = os.ReadFile(filepath.Join(p, ".env"))
	if !strings.Contains(string(env), "NC_IMAGE=nextcloud:28-apache@sha256:"+strings.Repeat("ab", 32)) {
		t.Fatalf("restore must use the manifest's images:\n%s", env)
	}
}

func TestPinnedAndUpgradeRules(t *testing.T) {
	d := "sha256:" + strings.Repeat("ef", 32)
	if got := Pinned("nextcloud:28-apache", &d); got != "nextcloud:28-apache@"+d {
		t.Fatalf("Pinned = %q", got)
	}
	bad := "md5:x"
	if got := Pinned("nextcloud:28-apache", &bad); got != "nextcloud:28-apache" {
		t.Fatalf("bad digest pinned: %q", got)
	}
	im := func(nc string) store.TenantImages { return store.TenantImages{Nextcloud: nc} }
	if _, err := CheckUpgrade(im("nextcloud:28-apache"), im("nextcloud:29-apache")); err != nil {
		t.Fatalf("28 -> 29: %v", err)
	}
	if _, err := CheckUpgrade(im("nextcloud:28-apache"), im("nextcloud:30-apache")); err == nil {
		t.Fatal("28 -> 30 must be refused")
	}
	if _, err := CheckUpgrade(im("nextcloud:29.0.4-apache"), im("nextcloud:28")); err == nil {
		t.Fatal("downgrade must be refused")
	}
	if w, err := CheckUpgrade(im("nextcloud:28-apache"), im("nextcloud:latest")); err != nil || w == "" {
		t.Fatalf("unversioned tag: warning %q, err %v", w, err)
	}
}

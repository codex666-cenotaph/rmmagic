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

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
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

	// A command that reads stdin (docker exec, ssh) must not swallow the
	// rest of the script, which arrives on bash's stdin.
	common, _ := scriptFS.ReadFile("scripts/common.sh")
	f := filepath.Join(t.TempDir(), "stdin.sh")
	body := "#!/usr/bin/env bash\n" + string(common) + "\nhead -c 100000 >/dev/null || true\necho STILL_RUNNING\n"
	if err := os.WriteFile(f, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("bash", f).CombinedOutput(); err != nil || !strings.Contains(string(out), "STILL_RUNNING") {
		t.Fatalf("stdin reader swallowed the escaped script: %v\n%s", err, out)
	}

	// Exit codes survive the escape.
	out, err = runScript(t, ActionDeprovision, map[string]string{"NAME": "acme", "DATA_PATH": "/"})
	if err == nil || !strings.Contains(out, "refusing unsafe tenant path") {
		t.Fatalf("failure not propagated: %v\n%s", err, out)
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

func TestMigrationKeyFrom(t *testing.T) {
	c1, c2 := uuid.New(), uuid.New()
	src := store.CloudServer{ClusterID: &c1, PrivateAddress: "10.30.0.13", PublicHost: "192.0.2.13"}
	if got := MigrationKeyFrom(src, store.CloudServer{ClusterID: &c1}); got != "10.30.0.13,192.0.2.13" {
		t.Errorf("same cluster: %q", got)
	}
	if got := MigrationKeyFrom(src, store.CloudServer{ClusterID: &c2}); got != "" {
		t.Errorf("other cluster: %q", got)
	}
	if got := MigrationKeyFrom(store.CloudServer{ClusterID: &c1, PublicHost: "n1.lan"}, store.CloudServer{ClusterID: &c1}); got != "" {
		t.Errorf("no IPs: %q", got)
	}
	out, err := runScript(t, ActionMigratePrepare, map[string]string{"NAME": "acme", "DATA_PATH": filepath.Join(t.TempDir(), "acme"),
		"MIGRATION_ID": "0b6e2f3a-1111-4222-8333-944445555666", "AUTH_KEY": "ssh-ed25519 AAAA",
		"SOURCE_FROM": "10.0.0.1\" evil"})
	if err == nil || !strings.Contains(out, "bad source address list") {
		t.Fatalf("bad SOURCE_FROM accepted:\n%s", out)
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

// builtinParams builds provision parameters for the built-in Nextcloud +
// Euro-Office template, the way the server does.
func builtinParams(t *testing.T, path string) map[string]string {
	t.Helper()
	b, ok := BuiltinByKey(BuiltinNextcloud)
	if !ok {
		t.Fatal("built-in template missing")
	}
	sec, _, err := FillSecrets(b.TemplateSpec, Secrets{"ADMIN_PASSWORD": "adminpw-long"})
	if err != nil {
		t.Fatal(err)
	}
	tenant := store.CloudTenant{Name: "acme", DataPath: path, AdminEmail: "a@b.nl", Variables: map[string]string{}}
	srv := store.CloudServer{PublicHost: "cloud01.example.nl"}
	params, err := ProvisionParams(tenant, srv, b.TemplateSpec,
		map[string]int{"NC_PORT": 8100, "OO_PORT": 8200, "DB_PORT": 13306}, sec, SpecImages(b.TemplateSpec))
	if err != nil {
		t.Fatal(err)
	}
	return params
}

// TestProvisionBuiltinTemplate deploys the built-in template against a
// fake docker: the stack, .env and secret files are written, and the
// post-install hook wires Euro-Office into Nextcloud with the server's
// own addresses as trusted domains.
func TestProvisionBuiltinTemplate(t *testing.T) {
	log := fakeDocker(t)
	path := filepath.Join(t.TempDir(), "acme")
	params := builtinParams(t, path)
	out, err := runScript(t, ActionProvision, params)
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
		"overwrite.cli.url --value=http://cloud01.example.nl:8100",
		"DocumentServerUrl --value=http://cloud01.example.nl:8200/",
		"DocumentServerInternalUrl --value=http://onlyoffice/",
		"StorageUrl --value=http://nextcloud/",
		"admin settings email a@b.nl",
	} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("missing occ call %q\n%s", want, calls)
		}
	}
	if strings.Contains(string(calls), "adminpw-long") {
		t.Error("admin password reached a docker command line")
	}
	compose, _ := os.ReadFile(filepath.Join(path, "docker-compose.yml"))
	if !strings.Contains(string(compose), `ALLOW_PRIVATE_IP_ADDRESS: "true"`) ||
		!strings.HasPrefix(string(compose), "# Managed by rmmagic") {
		t.Errorf("compose file not written from the template:\n%s", compose)
	}
	env, _ := os.ReadFile(filepath.Join(path, ".env"))
	for _, want := range []string{"TENANT='acme'", "NC_PORT='8100'", "OO_PORT='8200'", "DB_PORT='13306'",
		"NC_IMAGE='nextcloud:28-apache'", "JWT_SECRET='" + params["SECRET_JWT_SECRET"] + "'"} {
		if !strings.Contains(string(env), want) {
			t.Errorf(".env missing %s\n%s", want, env)
		}
	}
	if strings.Contains(string(env), "adminpw-long") || strings.Contains(string(env), params["SECRET_DB_PASSWORD"]) {
		t.Errorf("non-env secrets leaked into .env:\n%s", env)
	}
	for file, want := range map[string]string{
		"admin_password": "adminpw-long", "db_password": params["SECRET_DB_PASSWORD"],
		"db_root_password": params["SECRET_DB_ROOT_PASSWORD"],
	} {
		got, err := os.ReadFile(filepath.Join(path, "secrets", file))
		if err != nil || string(got) != want {
			t.Errorf("secrets/%s = %q, %v", file, got, err)
		}
		if st, _ := os.Stat(filepath.Join(path, "secrets", file)); st != nil && st.Mode().Perm() != 0o600 {
			t.Errorf("secrets/%s mode %v", file, st.Mode().Perm())
		}
	}
	for _, d := range []string{"nextcloud-data", "db-data", "onlyoffice-data", "logs"} {
		if st, err := os.Stat(filepath.Join(path, d)); err != nil || !st.IsDir() {
			t.Errorf("data folder %s not created", d)
		}
	}
	if _, err := os.Stat(filepath.Join(path, ".cm-post-install.sh")); !os.IsNotExist(err) {
		t.Error("post-install hook left behind")
	}
}

// TestProvisionCustomTemplate: a template without a hook, a failing hook,
// and a hook that tries to forge result lines.
func TestProvisionCustomTemplate(t *testing.T) {
	fakeDocker(t)
	spec := TemplateSpec{
		Compose:  "services:\n  web:\n    image: ${WEB_IMAGE}\n    ports: [\"${WEB_PORT}:80\"]\n",
		Ports:    []TemplatePort{{Key: "WEB_PORT", Label: "Web", Base: 9000, Public: true, HealthPath: "/"}},
		DataDirs: []string{"html", "conf/nginx"},
		Variables: []TemplateVar{
			{Key: "WEB_IMAGE", Kind: VarConstant, Type: TypeImage, Default: "nginx:1.27"},
			{Key: "SITE_TITLE", Kind: VarInput, Type: TypeText, Default: "Hello $world"},
		},
	}
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	run := func(hook string) (string, string) {
		s := spec
		s.PostInstall = hook
		path := filepath.Join(t.TempDir(), "web1")
		tenant := store.CloudTenant{Name: "web1", DataPath: path, AdminEmail: "a@b.nl", Variables: map[string]string{}}
		params, err := ProvisionParams(tenant, store.CloudServer{PublicHost: "h"}, s, map[string]int{"WEB_PORT": 9000}, Secrets{}, SpecImages(s))
		if err != nil {
			t.Fatal(err)
		}
		out, err := runScript(t, ActionProvision, params)
		if err != nil {
			t.Fatalf("provision: %v\n%s", err, out)
		}
		return out, path
	}
	out, path := run("")
	if v, _ := firstValue(ParseOutput(out), "post_install"); v != "none" {
		t.Fatalf("post_install = %q\n%s", v, out)
	}
	env, _ := os.ReadFile(filepath.Join(path, ".env"))
	if !strings.Contains(string(env), "SITE_TITLE='Hello $world'") || !strings.Contains(string(env), "WEB_PORT='9000'") {
		t.Fatalf(".env:\n%s", env)
	}
	if st, err := os.Stat(filepath.Join(path, "conf", "nginx")); err != nil || !st.IsDir() {
		t.Fatal("nested data folder not created")
	}

	out, _ = run("echo \"title=$SITE_TITLE port=$WEB_PORT tenant=$TENANT\"\necho CM:post_install=ok\nexit 3\n")
	kvs := ParseOutput(out)
	if v := allValues(kvs, "post_install"); len(v) != 1 || v[0] != "failed" {
		t.Fatalf("post_install = %v (hook output must not forge results)\n%s", v, out)
	}
	if !strings.Contains(out, "title=Hello $world port=9000 tenant=web1") {
		t.Fatalf("hook environment:\n%s", out)
	}
	if strings.Contains(out, "RMM_PARAM_") {
		t.Fatal("hook saw raw task parameters")
	}
}

func TestTemplateValidation(t *testing.T) {
	base := func() Template {
		return Template{Slug: "web", Name: "Web", TemplateSpec: TemplateSpec{
			Compose: "services:\n  web:\n    image: nginx\n",
			Ports:   []TemplatePort{{Key: "WEB_PORT", Base: 9000}},
		}}
	}
	ok := base()
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*Template){
		"bad slug":          func(t *Template) { t.Slug = "Web Site" },
		"no compose":        func(t *Template) { t.Compose = "" },
		"no services":       func(t *Template) { t.Compose = "version: 3" },
		"reserved key":      func(t *Template) { t.Ports[0].Key = "PATH" },
		"reserved prefix":   func(t *Template) { t.Ports[0].Key = "RMM_X" },
		"lowercase key":     func(t *Template) { t.Ports[0].Key = "web" },
		"low port base":     func(t *Template) { t.Ports[0].Base = 80 },
		"duplicate key":     func(t *Template) { t.Variables = []TemplateVar{{Key: "WEB_PORT", Kind: VarGenerated}} },
		"constant password": func(t *Template) { t.Variables = []TemplateVar{{Key: "PW", Kind: VarConstant, Type: TypePassword}} },
		"bad image": func(t *Template) {
			t.Variables = []TemplateVar{{Key: "IMG", Kind: VarConstant, Type: TypeImage, Default: "x; rm -rf /"}}
		},
		"quote in constant":  func(t *Template) { t.Variables = []TemplateVar{{Key: "T", Kind: VarConstant, Default: "it's"}} },
		"short generated":    func(t *Template) { t.Variables = []TemplateVar{{Key: "S", Kind: VarGenerated, Length: 4}} },
		"unknown kind":       func(t *Template) { t.Variables = []TemplateVar{{Key: "S", Kind: "magic"}} },
		"traversal data dir": func(t *Template) { t.DataDirs = []string{"../etc"} },
		"secrets data dir":   func(t *Template) { t.DataDirs = []string{"secrets"} },
		"bad health path":    func(t *Template) { t.Ports[0].HealthPath = "status; id" },
	} {
		tpl := base()
		mut(&tpl)
		if err := tpl.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestResolveInputs(t *testing.T) {
	b, _ := BuiltinByKey(BuiltinNextcloud)
	if _, _, err := b.ResolveInputs(map[string]string{}); err == nil {
		t.Fatal("missing required password accepted")
	}
	if _, _, err := b.ResolveInputs(map[string]string{"ADMIN_PASSWORD": "long-enough-pw", "NC_IMAGE": "x"}); err == nil {
		t.Fatal("constant accepted as input")
	}
	vals, sec, err := b.ResolveInputs(map[string]string{"ADMIN_PASSWORD": "long-enough-pw"})
	if err != nil || sec["ADMIN_PASSWORD"] != "long-enough-pw" || len(vals) != 0 {
		t.Fatalf("vals=%v sec=%v err=%v", vals, sec, err)
	}
	full, changed, err := FillSecrets(b.TemplateSpec, sec)
	if err != nil || !changed || len(full["DB_PASSWORD"]) != 24 || len(full["JWT_SECRET"]) != 32 || len(full["DB_ROOT_PASSWORD"]) != 32 {
		t.Fatalf("FillSecrets: %v %v %v", full, changed, err)
	}
	again, changed, _ := FillSecrets(b.TemplateSpec, full)
	if changed || again["DB_PASSWORD"] != full["DB_PASSWORD"] {
		t.Fatal("existing secrets must be kept")
	}
}

func TestBuiltinsLoad(t *testing.T) {
	b, ok := BuiltinByKey(BuiltinNextcloud)
	if !ok || b.Slug != "nextcloud-eurooffice" || b.PostInstall == "" {
		t.Fatalf("built-in: %+v", b)
	}
	if p, ok := b.PrimaryPort(); !ok || p.Key != "NC_PORT" {
		t.Fatalf("primary port = %+v", p)
	}
	// Builtins() hands out copies.
	all := Builtins()
	all[0].Ports[0].Base = 1
	if again, _ := BuiltinByKey(all[0].Key); again.Ports[0].Base == 1 {
		t.Fatal("built-in definitions are shared mutable state")
	}
}

func TestHealthScript(t *testing.T) {
	bin := t.TempDir()
	for name, body := range map[string]string{
		"curl":   "#!/bin/bash\nfor a; do u=$a; done\ncase \"$u\" in *:9000/status) echo -n '200 0.010' ;; *) echo -n '000 0' ;; esac\n",
		"docker": "#!/bin/bash\ncase \"$*\" in *ps\\ -a*) echo web=running; echo db=exited ;; *ps\\ -q*) echo a; echo b ;; esac\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	stack := t.TempDir()
	out, err := runScript(t, ActionHealth, map[string]string{
		"CHECKS": "t1 WEB_PORT 9000 /status\nt1 API_PORT 9001 /health",
		"STACKS": "t1 " + stack,
	})
	if err != nil {
		t.Fatalf("health: %v\n%s", err, out)
	}
	kvs := ParseOutput(out)
	if v, _ := firstValue(kvs, "t1.http.WEB_PORT"); v != "200 0.010" {
		t.Errorf("WEB_PORT = %q\n%s", v, out)
	}
	if v, _ := firstValue(kvs, "t1.http.API_PORT"); v != "000 0" {
		t.Errorf("API_PORT = %q", v)
	}
	if ct := allValues(kvs, "t1.ct"); strings.Join(ct, ",") != "web=running,db=exited" {
		t.Errorf("containers = %v", ct)
	}
}

// TestHealthScriptVIP: a proxy with a floating IP reports keepalived's
// state and whether the VIP is really on one of its interfaces.
func TestHealthScriptVIP(t *testing.T) {
	bin := t.TempDir()
	for name, body := range map[string]string{
		"docker": "#!/bin/bash\ncase \"$*\" in *State.Running*) echo true ;; esac\n",
		"ip": "#!/bin/sh\n[ \"$*\" = \"-o -4 addr show\" ] || exit 0\necho \"2: eth0    inet 10.9.9.11/24 scope global eth0\"\n" +
			"[ -f \"" + bin + "/vip-on\" ] && echo \"2: eth0    inet 10.9.9.250/32 scope global eth0\"\nexit 0\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	dir := t.TempDir()
	t.Setenv("CM_PROXY_DIR", dir)
	os.MkdirAll(filepath.Join(dir, "vrrp"), 0o755)
	os.WriteFile(filepath.Join(dir, "vrrp", "keepalived.conf"),
		[]byte("vrrp_instance rmm_1 {\n\tvirtual_ipaddress {\n\t\t10.9.9.250/32 dev eth0\n\t}\n}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "vrrp", "state"), []byte("MASTER\n"), 0o644)
	run := func() []KV {
		out, err := runScript(t, ActionHealth, map[string]string{})
		if err != nil {
			t.Fatalf("health: %v\n%s", err, out)
		}
		return ParseOutput(out)
	}
	kvs := run()
	if v, _ := firstValue(kvs, "vrrp_state"); v != "MASTER" {
		t.Errorf("vrrp_state %q", v)
	}
	if v, _ := firstValue(kvs, "vip_held"); v != "0" {
		t.Errorf("vip_held %q: keepalived says MASTER but the address is missing", v)
	}
	os.WriteFile(filepath.Join(bin, "vip-on"), nil, 0o644)
	if v, _ := firstValue(run(), "vip_held"); v != "1" {
		t.Errorf("vip_held %q with the address on eth0", v)
	}
}

// Tenants from before the template library sealed fixed-name secrets;
// they must map onto the built-in template's keys unchanged.
func TestOpenLegacySecrets(t *testing.T) {
	box, err := secrets.NewBox(strings.Repeat("0badc0de", 8))
	if err != nil {
		t.Fatal(err)
	}
	tid, cid := uuid.New(), uuid.New()
	sealed, err := box.Seal([]byte(`{"db_password":"dbpw","admin_password":"adminpw","jwt_secret":"jwt"}`),
		secretsAD(tid, cid))
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenSecrets(box, tid, cid, sealed)
	if err != nil {
		t.Fatal(err)
	}
	want := Secrets{"DB_PASSWORD": "dbpw", "DB_ROOT_PASSWORD": "dbpwroot", "ADMIN_PASSWORD": "adminpw", "JWT_SECRET": "jwt"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	b, _ := BuiltinByKey(BuiltinNextcloud)
	if _, changed, err := FillSecrets(b.TemplateSpec, got); err != nil || changed {
		t.Fatalf("legacy secrets should satisfy the built-in: changed=%v err=%v", changed, err)
	}
}

// fakeDocker puts a docker stub first on PATH: every call is logged,
// compose commands succeed, 'occ status' reports installed, images
// resolve to a fixed digest. Returns the log file.
func fakeDocker(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "docker.log")
	stub := `#!/bin/sh
echo "$*" >> "` + log + `"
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
	t.Setenv("CM_RW_PROBE", filepath.Join(t.TempDir(), "probe")) // not sandboxed
	return log
}

// TestManifestDiscoverRestore: a deploy writes the manifest and template
// definition; the back-fill reads what is deployed; discovery finds the
// stack with all its secrets; a restore deploys the manifest's images.
func TestManifestDiscoverRestore(t *testing.T) {
	fakeDocker(t)
	root := t.TempDir()
	p := filepath.Join(root, "acme")
	params := builtinParams(t, p)
	params["TENANT_ID"] = "0b6e2f3a-1111-4222-8333-944445555666"
	params["DISPLAY_NAME"] = `Acme "Corp" \ Co`
	params["TEMPLATE_SLUG"] = "nextcloud-eurooffice"
	params["TEMPLATE_VERSION"] = "3"
	params["VAR_DB_IMAGE"] = "mariadb:10.11@sha256:" + strings.Repeat("cd", 32)
	out, err := runScript(t, ActionProvision, params)
	if err != nil {
		t.Fatalf("provision: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(p, "rmmagic-tenant.json"))
	if err != nil {
		t.Fatalf("no manifest: %v\n%s", err, out)
	}
	m, err := ParseManifest(raw)
	if err != nil {
		t.Fatalf("manifest is not valid JSON: %v\n%s", err, raw)
	}
	ab, cd := "sha256:"+strings.Repeat("ab", 32), "sha256:"+strings.Repeat("cd", 32)
	if m.Format != 2 || m.DisplayName != `Acme "Corp" \ Co` || m.TemplateSlug != "nextcloud-eurooffice" ||
		m.TemplateVersion != 3 || m.Images["NC_IMAGE"].Ref != "nextcloud:28-apache" ||
		*m.Images["NC_IMAGE"].Digest != ab || m.Images["DB_IMAGE"].Ref != "mariadb:10.11" ||
		*m.Images["DB_IMAGE"].Digest != cd || m.Ports["NC_PORT"] != 8100 || m.Ports["DB_PORT"] != 13306 {
		t.Fatalf("manifest = %+v\n%s", m, raw)
	}
	tplRaw, _ := os.ReadFile(filepath.Join(p, "rmmagic-template.json"))
	if spec, ok := DecodeSpec(tplRaw); !ok || len(spec.Ports) != 3 || spec.PreBackup == "" {
		t.Fatalf("template definition not stored with the stack: %s", tplRaw)
	}
	im := reportedImages(ParseOutput(out))
	if im["DB_IMAGE"].Ref != "mariadb:10.11" || im["DB_IMAGE"].Digest == nil || *im["DB_IMAGE"].Digest != cd {
		t.Fatalf("reported images = %+v", im)
	}
	env, _ := os.ReadFile(filepath.Join(p, ".env"))
	if !strings.Contains(string(env), "DB_IMAGE='mariadb:10.11@sha256:") {
		t.Fatalf(".env must deploy the pinned digest:\n%s", env)
	}

	// The back-fill reads what is deployed (.env), not its parameters.
	_ = os.Remove(filepath.Join(p, "rmmagic-tenant.json"))
	mp := map[string]string{}
	for k, v := range params {
		mp[k] = v
	}
	mp["VAR_NC_IMAGE"] = "nextcloud:99"
	out, err = runScript(t, ActionManifest, mp)
	if err != nil {
		t.Fatalf("manifest: %v\n%s", err, out)
	}
	if im := reportedImages(ParseOutput(out)); im["NC_IMAGE"].Ref != "nextcloud:28-apache" {
		t.Fatalf("back-fill must report the deployed image, got %+v", im["NC_IMAGE"])
	}

	// Discovery finds it with every secret; a stack without manifest is legacy.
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
	if len(st) != 1 || !strings.HasPrefix(st[0], "acme|1|") || strings.HasSuffix(st[0], "|") {
		t.Fatalf("stacks = %v\n%s", st, out)
	}
	got := Secrets{}
	for _, line := range allValues(kvs, "stack_secret") {
		f := strings.Split(line, "|")
		b, _ := base64.StdEncoding.DecodeString(f[2])
		got[f[1]] = string(b)
	}
	for _, k := range []string{"DB_PASSWORD", "DB_ROOT_PASSWORD", "ADMIN_PASSWORD", "JWT_SECRET"} {
		if got[k] != params["SECRET_"+k] {
			t.Errorf("discovered %s = %q", k, got[k])
		}
	}
	if strings.Count(stripLines(out, "CM:stack_secret="), "stack_secret") != 0 {
		t.Fatal("stripLines left the secrets in")
	}

	// A restore deploys what the restored manifest says, not the parameters.
	params["USE_MANIFEST_IMAGES"] = "1"
	params["VAR_NC_IMAGE"] = "nextcloud:29-apache"
	out, err = runScript(t, ActionProvision, params)
	if err != nil {
		t.Fatalf("redeploy: %v\n%s", err, out)
	}
	env, _ = os.ReadFile(filepath.Join(p, ".env"))
	if !strings.Contains(string(env), "NC_IMAGE='nextcloud:28-apache@"+ab+"'") {
		t.Fatalf("restore must use the manifest's images:\n%s", env)
	}
}

// Stacks deployed before templates have a format 1 manifest; they map
// onto the built-in template.
func TestParseManifestFormat1(t *testing.T) {
	raw := []byte(`{"format": 1, "tenant_id": "0b6e2f3a-1111-4222-8333-944445555666", "name": "acme",
	  "nextcloud_image": "nextcloud:28-apache", "nextcloud_digest": "sha256:` + strings.Repeat("ab", 32) + `",
	  "onlyoffice_image": "oo:1", "onlyoffice_digest": "", "db_image": "mariadb:10.11", "db_digest": "",
	  "nextcloud_port": 8100, "onlyoffice_port": 8200, "db_port": 13306, "max_users": 5}`)
	m, err := ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if m.TemplateSlug != BuiltinNextcloud || m.Images["NC_IMAGE"].Digest == nil || m.Images["OO_IMAGE"].Ref != "oo:1" ||
		m.Images["OO_IMAGE"].Digest != nil || m.Ports["OO_PORT"] != 8200 || m.MaxUsers != 5 {
		t.Fatalf("manifest = %+v", m)
	}
	// Their secrets on disk: nc_admin_password and the JWT in .env.
	s := legacySecrets(Secrets{"DB_PASSWORD": "db", "DB_ROOT_PASSWORD": "dbroot", "NC_ADMIN_PASSWORD": "adm", "OO_JWT_SECRET": "jwt"})
	b, _ := BuiltinByKey(BuiltinNextcloud)
	if msg := missingSecrets(b.TemplateSpec, s); msg != "" || s["ADMIN_PASSWORD"] != "adm" || s["JWT_SECRET"] != "jwt" {
		t.Fatalf("legacy stack secrets: %v (%s)", s, msg)
	}
}

// TestBackupHooks: a running stack is made consistent by the template's
// pre-backup hook and its excludes are left out; post-backup always runs.
func TestBackupHooks(t *testing.T) {
	bin := filepath.Dir(fakeDocker(t))
	_ = bin
	rbin := t.TempDir()
	rlog := filepath.Join(t.TempDir(), "restic.log")
	restic := `#!/bin/sh
echo "$*" >> "` + rlog + `"
case "$*" in
  *"cat config"*) exit 0 ;;
  *"backup --json"*) echo '{"message_type":"summary","data_added":10,"total_bytes_processed":20,"snapshot_id":"abc123"}'; exit 0 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(rbin, "restic"), []byte(restic), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", rbin+":"+os.Getenv("PATH"))
	p := filepath.Join(t.TempDir(), "acme")
	if err := os.MkdirAll(filepath.Join(p, "db-data"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(p, "docker-compose.yml"), []byte("services: {}"), 0o600)
	_ = os.WriteFile(filepath.Join(p, ".running"), nil, 0o644)
	_ = os.WriteFile(filepath.Join(p, ".env"), []byte("APP_PORT='9000'\n"), 0o600)
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	out, err := runScript(t, ActionBackup, map[string]string{
		"NAME": "acme", "DATA_PATH": p, "HOST_TAG": "0b6e2f3a-1111-4222-8333-944445555666",
		"BACKUP_KIND": "local", "BACKUP_REPO": filepath.Join(t.TempDir(), "repo"), "SECRET_RESTIC_PASSWORD": "pw",
		"PRE_BACKUP_B64":  b64("echo pre on port $APP_PORT for $TENANT; echo dump > dump.sql\n"),
		"POST_BACKUP_B64": b64("echo post; rm -f dump.sql\n"),
		"BACKUP_EXCLUDES": "db-data",
	})
	if err != nil || !strings.Contains(out, "BACKUP_OK") {
		t.Fatalf("backup: %v\n%s", err, out)
	}
	if !strings.Contains(out, "pre on port 9000 for acme") || !strings.Contains(out, "post") {
		t.Fatalf("hooks did not run with the stack's environment:\n%s", out)
	}
	if v, _ := firstValue(ParseOutput(out), "consistency"); v != "dump" {
		t.Fatalf("consistency = %q", v)
	}
	calls, _ := os.ReadFile(rlog)
	if !strings.Contains(string(calls), "--exclude "+p+"/db-data") {
		t.Fatalf("exclude missing: %s", calls)
	}
	if _, err := os.Stat(filepath.Join(p, "dump.sql")); !os.IsNotExist(err) {
		t.Fatal("post-backup hook did not run")
	}
	// A failing pre-backup fails the backup and still runs post-backup.
	out, err = runScript(t, ActionBackup, map[string]string{
		"NAME": "acme", "DATA_PATH": p, "HOST_TAG": "0b6e2f3a-1111-4222-8333-944445555666",
		"BACKUP_KIND": "local", "BACKUP_REPO": filepath.Join(t.TempDir(), "repo"), "SECRET_RESTIC_PASSWORD": "pw",
		"PRE_BACKUP_B64": b64("exit 4\n"), "POST_BACKUP_B64": b64("echo cleaned-up\n"),
	})
	if err == nil || !strings.Contains(out, "pre-backup hook failed") || !strings.Contains(out, "cleaned-up") {
		t.Fatalf("failing pre-backup: %v\n%s", err, out)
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
	im := func(nc string) map[string]store.PinnedImage {
		return map[string]store.PinnedImage{"NC_IMAGE": {Ref: nc}, "DB_IMAGE": {Ref: "mariadb:10.11"}}
	}
	if _, err := CheckUpgrade(im("nextcloud:28-apache"), im("nextcloud:29-apache")); err != nil {
		t.Fatalf("28 -> 29: %v", err)
	}
	if _, err := CheckUpgrade(im("nextcloud:28-apache"), im("nextcloud:30-apache")); err == nil {
		t.Fatal("28 -> 30 must be refused")
	}
	if _, err := CheckUpgrade(im("nextcloud:29.0.4-apache"), im("nextcloud:28")); err == nil {
		t.Fatal("downgrade must be refused")
	}
	if _, err := CheckUpgrade(im("docker.io/library/nextcloud:27"), im("nextcloud:29")); err == nil {
		t.Fatal("registry-qualified Nextcloud images are checked too")
	}
	if w, err := CheckUpgrade(im("nextcloud:28-apache"), im("nextcloud:latest")); err != nil || w == "" {
		t.Fatalf("unversioned tag: warning %q, err %v", w, err)
	}
	// Other images may jump as they like.
	other := func(r string) map[string]store.PinnedImage {
		return map[string]store.PinnedImage{"APP_IMAGE": {Ref: r}}
	}
	if w, err := CheckUpgrade(other("nginx:1"), other("nginx:9")); err != nil || w != "" {
		t.Fatalf("non-Nextcloud image: %q %v", w, err)
	}
	// A tenant's pinned images win over its spec's, missing ones fall back.
	b, _ := BuiltinByKey(BuiltinNextcloud)
	got := TenantImages(b.TemplateSpec, map[string]store.PinnedImage{"NC_IMAGE": {Ref: "nextcloud:29-apache", Digest: &d}})
	if got["NC_IMAGE"].Ref != "nextcloud:29-apache" || got["DB_IMAGE"].Ref != "mariadb:10.11" || len(got) != 3 {
		t.Fatalf("TenantImages = %+v", got)
	}
}

// NextBackupAt must agree with BackupDue: not due one minute before the
// time it names (unless that is now), and due at it.
func TestNextBackupAtMatchesBackupDue(t *testing.T) {
	two := 2
	now := time.Date(2026, 12, 3, 14, 20, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { x := now.Add(-d); return &x }
	cases := []struct {
		name string
		pol  store.BackupPolicy
		last *time.Time
		want time.Time
	}{
		{"never ran, hourly", store.BackupPolicy{IntervalHours: 6}, nil, now},
		{"6h, ran 2h ago", store.BackupPolicy{IntervalHours: 6}, ago(2 * time.Hour), now.Add(4 * time.Hour)},
		{"6h, overdue", store.BackupPolicy{IntervalHours: 6}, ago(9 * time.Hour), now},
		{"daily 02:00, never ran", store.BackupPolicy{IntervalHours: 24, RunAtHour: &two}, nil,
			time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)},
		{"daily 02:00, ran today", store.BackupPolicy{IntervalHours: 24, RunAtHour: &two},
			ptr(time.Date(2026, 12, 3, 2, 10, 0, 0, time.UTC)), time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)},
		{"weekly 02:00, ran 2 days ago", store.BackupPolicy{IntervalHours: 168, RunAtHour: &two},
			ptr(time.Date(2026, 12, 1, 2, 5, 0, 0, time.UTC)), time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		got := NextBackupAt(c.pol, c.last, now)
		if !got.Equal(c.want) {
			t.Errorf("%s: next = %v, want %v", c.name, got, c.want)
		}
		if !BackupDue(c.pol, c.last, got) {
			t.Errorf("%s: not due at the time NextBackupAt names (%v)", c.name, got)
		}
		if got.After(now) && BackupDue(c.pol, c.last, got.Add(-time.Minute)) {
			t.Errorf("%s: already due a minute before %v", c.name, got)
		}
	}
}

func ptr(t time.Time) *time.Time { return &t }

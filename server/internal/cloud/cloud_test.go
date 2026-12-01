package cloud

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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

	// Exit codes survive the escape.
	out, err = runScript(t, ActionDeprovision, map[string]string{"NAME": "acme", "DATA_PATH": "/"})
	if err == nil || !strings.Contains(out, "refusing unsafe tenant path") {
		t.Fatalf("failure not propagated: %v\n%s", err, out)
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
		map[string]int{"NC_PORT": 8100, "OO_PORT": 8200, "DB_PORT": 13306}, sec)
	if err != nil {
		t.Fatal(err)
	}
	return params
}

// fakeDocker puts a docker stub first in PATH that logs its arguments
// and reports Nextcloud as installed.
func fakeDocker(t *testing.T) string {
	t.Helper()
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
	return log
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
		params, err := ProvisionParams(tenant, store.CloudServer{PublicHost: "h"}, s, map[string]int{"WEB_PORT": 9000}, Secrets{})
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

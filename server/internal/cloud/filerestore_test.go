package cloud

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// fakeRestic emulates the restic commands the snapshot scripts use, with
// the JSON shapes restic 0.17 prints: a "snapshot" is a copy of the folder.
const fakeRestic = `#!/bin/bash
repo="$RESTIC_REPOSITORY"
esc() { printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g; s/&/\\u0026/g; s/</\\u003c/g; s/>/\\u003e/g'; }
node() { # path [prefix] -> a node; type and size from the copy
	local p="$1" f="$repo/snap$1" t=file s=0
	if [ -d "$f" ]; then t=dir; else s=$(stat -c %s "$f"); fi
	printf '{"name":"%s","type":"%s","path":"%s","size":%s,"mtime":"2026-12-01T10:00:00Z","message_type":"node"}' \
		"$(esc "$(basename "$p")")" "$t" "$(esc "$p")" "$s"
}
cmd=""
for a in "$@"; do case "$a" in cat | init | backup | snapshots | ls | find | restore) cmd=$a; break ;; esac; done
case "$cmd" in
cat) [ -f "$repo/src" ] ;;
init) mkdir -p "$repo" ;;
backup)
	src="${@: -1}"
	rm -rf "$repo/snap" && mkdir -p "$repo/snap$(dirname "$src")" && cp -a "$src" "$repo/snap$src"
	printf '%s' "$src" >"$repo/src"
	echo '{"message_type":"summary","snapshot_id":"d105bb44e11acc415a2e05baa63667a8ecb84a0726e24ea5326062a438d61e5c"}'
	;;
snapshots) printf '[{"paths":["%s"],"hostname":"h","id":"d105bb44"}]\n' "$(esc "$(cat "$repo/src")")" ;;
ls)
	dir="${@: -1}"
	echo '{"message_type":"snapshot","paths":["x"]}'
	node "$dir"; echo
	for f in "$repo/snap$dir"/* "$repo/snap$dir"/.[!.]*; do
		[ -e "$f" ] || continue
		node "${f#"$repo/snap"}"; echo
	done
	;;
find)
	pat="${@: -1}"; q=${pat#\*}; q=${q%\*}
	out=""
	while IFS= read -r f; do
		# find's nodes start with the path and have no name.
		n=$(node "${f#"$repo/snap"}" | sed 's/^{"name":"[^"]*","type":\("[^"]*"\),\("path":"[^"]*"\),/{\2,"type":\1,/')
		out="$out${out:+,}$n"
	done < <(find "$repo/snap" -mindepth 1 -iname "*$q*" | sort)
	printf '[{"matches":[%s],"hits":1,"snapshot":"d105bb44"}]\n' "$out"
	;;
restore)
	target="" incs=()
	while [ $# -gt 0 ]; do
		case "$1" in --target) target=$2; shift 2 ;; --include) incs+=("$2"); shift 2 ;; *) shift ;; esac
	done
	for i in "${incs[@]}"; do
		p=$(printf '%s' "$i" | sed 's/\\\(.\)/\1/g')
		[ -e "$repo/snap$p" ] || continue
		mkdir -p "$target$(dirname "$p")" && cp -a "$repo/snap$p" "$target$p"
	done
	;;
esac
`

// snapshotEnv makes a tenant folder with a snapshot of it and returns the
// folder and the params every snapshot script needs. A real restic is used
// when RMM_TEST_RESTIC names one; otherwise the fake above.
func snapshotEnv(t *testing.T) (string, map[string]string) {
	t.Helper()
	bin := t.TempDir()
	if real := os.Getenv("RMM_TEST_RESTIC"); real != "" {
		if err := os.Symlink(real, filepath.Join(bin, "restic")); err != nil {
			t.Fatal(err)
		}
	} else if err := os.WriteFile(filepath.Join(bin, "restic"), []byte(fakeRestic), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	p := filepath.Join(t.TempDir(), "acme")
	files := map[string]string{
		"data/alice/files/Docs/Report.txt":      "v1",
		"data/alice/files/Docs/notes.md":        "notes",
		"data/alice/files/b&c<d>.txt":           "amp",
		"data/alice/files/[weird] *name?.txt":   "glob",
		"data/alice/files/Photos/Holiday/1.jpg": "jpg",
		"docker-compose.yml":                    "services: {}",
		".env":                                  "APP_PORT='9000'\n",
	}
	for f, c := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(p, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, f), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repo := filepath.Join(t.TempDir(), "repo")
	pw := filepath.Join(t.TempDir(), "pw")
	_ = os.WriteFile(pw, []byte("pw"), 0o600)
	env := append(os.Environ(), "RESTIC_REPOSITORY="+repo, "RESTIC_PASSWORD_FILE="+pw)
	for _, args := range [][]string{{"init", "-q"}, {"backup", "--json", "-q", "--host", "h", p}} {
		cmd := exec.Command("restic", args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("restic %v: %v\n%s", args, err, out)
		}
		if args[0] == "backup" {
			m := regexp.MustCompile(`"snapshot_id":"([0-9a-f]+)"`).FindStringSubmatch(string(out))
			if m == nil {
				t.Fatalf("no snapshot id:\n%s", out)
			}
			return p, map[string]string{
				"NAME": "acme", "DATA_PATH": p, "SNAPSHOT": m[1], "HOST_TAG": "h",
				"BACKUP_KIND": "local", "BACKUP_REPO": repo, "SECRET_RESTIC_PASSWORD": "pw",
			}
		}
	}
	panic("unreachable")
}

func with(base map[string]string, kv ...string) map[string]string {
	m := map[string]string{}
	for k, v := range base {
		m[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func readFile(t *testing.T, f string) string {
	t.Helper()
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSnapshotListAndFind(t *testing.T) {
	_, params := snapshotEnv(t)
	task := store.CloudTask{}

	out, err := runScript(t, ActionSnapshotList, with(params, "REL", "data/alice/files"))
	if err != nil {
		t.Fatalf("ls: %v\n%s", err, out)
	}
	res := snapshotListResult(task, true, ParseOutput(out), out).(map[string]any)
	var got []string
	for _, e := range res["entries"].([]SnapshotEntry) {
		got = append(got, e.Type+":"+e.Path)
	}
	want := "dir:data/alice/files/Docs,dir:data/alice/files/Photos,file:data/alice/files/[weird] *name?.txt," +
		"file:data/alice/files/b&c<d>.txt"
	if strings.Join(got, ",") != want || res["path"] != "data/alice/files" {
		t.Fatalf("ls = %v (%v)\n%s", got, res["path"], out)
	}

	// The template's root missing from the snapshot: the tenant folder.
	out, err = runScript(t, ActionSnapshotList, with(params, "REL", "nextcloud-data/data", "FALLBACK_ROOT", "1"))
	if err != nil {
		t.Fatalf("ls fallback: %v\n%s", err, out)
	}
	res = snapshotListResult(task, true, ParseOutput(out), out).(map[string]any)
	got = nil
	for _, e := range res["entries"].([]SnapshotEntry) {
		got = append(got, e.Path)
	}
	if strings.Join(got, ",") != "data,.env,docker-compose.yml" || res["path"] != "" {
		t.Fatalf("fallback = %v (%q)\n%s", got, res["path"], out)
	}

	task.Parameters = []byte(`{"QUERY":"REP"}`)
	out, err = runScript(t, ActionSnapshotFind, with(params, "QUERY", "REP"))
	if err != nil {
		t.Fatalf("find: %v\n%s", err, out)
	}
	fr := snapshotFindResult(task, true, ParseOutput(out), out).(map[string]any)
	m := fr["matches"].([]SnapshotEntry)
	if len(m) != 1 || m[0].Path != "data/alice/files/Docs/Report.txt" || m[0].Name != "Report.txt" || m[0].Size != 2 {
		t.Fatalf("find = %+v\n%s", m, out)
	}
	out, err = runScript(t, ActionSnapshotFind, with(params, "QUERY", "c<d"))
	if err != nil {
		t.Fatalf("find: %v\n%s", err, out)
	}
	m = snapshotFindResult(task, true, ParseOutput(out), out).(map[string]any)["matches"].([]SnapshotEntry)
	if len(m) != 1 || m[0].Path != "data/alice/files/b&c<d>.txt" {
		t.Fatalf("find c<d = %+v\n%s", m, out)
	}
	if out, err := runScript(t, ActionSnapshotFind, with(params, "QUERY", "*")); err == nil {
		t.Fatalf("glob search accepted:\n%s", out)
	}
}

func TestFileRestoreScript(t *testing.T) {
	p, params := snapshotEnv(t)
	docs := filepath.Join(p, "data/alice/files/Docs")
	// Changed since the snapshot.
	_ = os.WriteFile(filepath.Join(docs, "Report.txt"), []byte("v2"), 0o644)
	_ = os.WriteFile(filepath.Join(docs, "new.txt"), []byte("new"), 0o644)
	_ = os.Remove(filepath.Join(p, "data/alice/files/[weird] *name?.txt"))
	b64 := base64.StdEncoding.EncodeToString

	// Beside: into "Restored <stamp>", nothing overwritten; a second run
	// with the same stamp doesn't clobber the first.
	for i, want := range []string{"Report.txt", "Report.txt (2)"} {
		out, err := runScript(t, ActionFileRestore, with(params, "MODE", "beside", "STAMP", "2026-12-04 10.15",
			"PATHS", "data/alice/files/Docs/Report.txt\ndata/alice/files/[weird] *name?.txt\ndata/alice/gone.txt",
			"POST_FILE_RESTORE_B64", b64([]byte("printf '%s\\n' \"$RESTORED_PATHS\" > hook.out; echo running=$STACK_RUNNING\n"))))
		if err != nil || !strings.Contains(out, "FILE_RESTORE_OK") {
			t.Fatalf("beside %d: %v\n%s", i, err, out)
		}
		kvs := ParseOutput(out)
		paths := allValues(kvs, "restored_path")
		wantPath := "data/alice/files/Docs/Restored 2026-12-04 10.15/" + want
		if len(paths) != 2 || paths[0] != wantPath {
			t.Fatalf("restored = %q\n%s", paths, out)
		}
		if v, _ := firstValue(kvs, "missing"); v != "1" {
			t.Fatalf("missing = %q\n%s", v, out)
		}
		if v, _ := firstValue(kvs, "post_file_restore"); v != "ok" || !strings.Contains(out, "running=0") {
			t.Fatalf("hook: %q\n%s", v, out)
		}
		if got := readFile(t, filepath.Join(p, wantPath)); got != "v1" {
			t.Fatalf("restored copy = %q", got)
		}
		if got := readFile(t, filepath.Join(p, "hook.out")); got != strings.Join(paths, "\n")+"\n" {
			t.Fatalf("hook saw %q", got)
		}
	}
	if got := readFile(t, filepath.Join(docs, "Report.txt")); got != "v2" {
		t.Fatalf("beside overwrote the original: %q", got)
	}
	if got := readFile(t, filepath.Join(p, "data/alice/files/Restored 2026-12-04 10.15/[weird] *name?.txt")); got != "glob" {
		t.Fatalf("glob-named file = %q", got)
	}

	// Overwrite a folder: old versions back, files added since stay.
	out, err := runScript(t, ActionFileRestore, with(params, "MODE", "overwrite", "STAMP", "2026-12-04 10.20",
		"PATHS", "data/alice/files/Docs"))
	if err != nil || !strings.Contains(out, "FILE_RESTORE_OK") {
		t.Fatalf("overwrite: %v\n%s", err, out)
	}
	if v := allValues(ParseOutput(out), "restored_path"); len(v) != 1 || v[0] != "data/alice/files/Docs" {
		t.Fatalf("restored = %q", v)
	}
	if v, _ := firstValue(ParseOutput(out), "post_file_restore"); v != "none" {
		t.Fatalf("post_file_restore = %q", v)
	}
	if got := readFile(t, filepath.Join(docs, "Report.txt")); got != "v1" {
		t.Fatalf("not overwritten: %q", got)
	}
	if got := readFile(t, filepath.Join(docs, "new.txt")); got != "new" {
		t.Fatalf("newer file lost: %q", got)
	}
	if _, err := os.Stat(p + ".filerestore-" + "x"); err == nil {
		t.Fatal("staging left behind")
	}
	if m, _ := filepath.Glob(p + ".filerestore-*"); len(m) != 0 {
		t.Fatalf("staging left behind: %v", m)
	}

	// Nothing that exists: a failure. A failing hook: a warning.
	out, err = runScript(t, ActionFileRestore, with(params, "MODE", "overwrite", "STAMP", "2026-12-04 10.20",
		"PATHS", "data/nope"))
	if err == nil || strings.Contains(out, "FILE_RESTORE_OK") {
		t.Fatalf("restoring nothing succeeded:\n%s", out)
	}
	out, err = runScript(t, ActionFileRestore, with(params, "MODE", "overwrite", "STAMP", "2026-12-04 10.20",
		"PATHS", "data/alice/files/b&c<d>.txt", "POST_FILE_RESTORE_B64", b64([]byte("exit 3\n"))))
	if err != nil || !strings.Contains(out, "FILE_RESTORE_OK") {
		t.Fatalf("hook failure failed the restore: %v\n%s", err, out)
	}
	if v, _ := firstValue(ParseOutput(out), "post_file_restore"); v != "failed" {
		t.Fatalf("post_file_restore = %q\n%s", v, out)
	}

	// Unsafe and managed paths are refused before restic runs.
	for _, bad := range []string{"../etc/passwd", "/etc/passwd", "data/../../x", "-rf", ".env", "secrets/db",
		"data//x", "data/./x"} {
		out, err := runScript(t, ActionFileRestore, with(params, "MODE", "overwrite", "STAMP", "2026-12-04 10.20",
			"PATHS", bad))
		if err == nil || !strings.Contains(out, "ERROR:") {
			t.Fatalf("%q accepted:\n%s", bad, out)
		}
	}
}

func TestCleanRestorePaths(t *testing.T) {
	spec := TemplateSpec{BackupExcludes: []string{"db-data"}}
	got, err := CleanRestorePaths([]string{"/data/a/", "data/a b", "data/a/b/c", "data/c", "data/c", "db-data/x"}, RestoreBeside, spec)
	if err != nil || strings.Join(got, ",") != "data/a,data/a b,data/c,db-data/x" {
		t.Fatalf("beside = %v, %v", got, err)
	}
	if _, err := CleanRestorePaths([]string{"db-data/x"}, RestoreOverwrite, spec); err == nil {
		t.Fatal("overwriting the database folder accepted")
	}
	for _, bad := range []string{"..", "a/../b", ".env", "docker-compose.yml", "secrets/x", "a\\b", "-x"} {
		if _, err := CleanRestorePaths([]string{bad}, RestoreBeside, spec); err == nil {
			t.Errorf("%q accepted", bad)
		} else if _, ok := err.(InputError); !ok {
			t.Errorf("%q: %T is not an InputError", bad, err)
		}
	}
	if _, err := CleanRestorePaths(nil, RestoreBeside, spec); err == nil {
		t.Fatal("empty selection accepted")
	}
	if _, err := CleanRestorePaths([]string{"a"}, "replace", spec); err == nil {
		t.Fatal("bad mode accepted")
	}
}

// The backup destination's credentials are for restic only: template
// hooks never see them, in any task (a backup's pre-backup hook, the
// deploy hooks a restore runs with HOOK_SECRETS, a file restore's hook).
func TestHooksDontSeeBackupCredentials(t *testing.T) {
	p := filepath.Join(t.TempDir(), "acme")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	// The stack's own .env may set AWS_* for the app: that stays.
	_ = os.WriteFile(filepath.Join(p, ".env"), []byte("AWS_DEFAULT_REGION='app-region'\n"), 0o600)
	hook := base64.StdEncoding.EncodeToString([]byte(
		`echo "seen: key=${AWS_ACCESS_KEY_ID:-} secret=${AWS_SECRET_ACCESS_KEY:-} pwfile=${RESTIC_PASSWORD_FILE:-}` +
			` repo=${RESTIC_REPOSITORY:-} ssh=${BACKUP_SSH_KEY:-} pw=${RESTIC_PASSWORD:-} tok=${AWS_SESSION_TOKEN:-}` +
			` region=$AWS_DEFAULT_REGION db=${DB_PASSWORD:-}"`))
	cmd := exec.Command("bash", "-c", `source scripts/common.sh
export AWS_ACCESS_KEY_ID=AKIA-LEAK AWS_SECRET_ACCESS_KEY=s3-secret-leak RESTIC_PASSWORD_FILE=/tmp/pw-leak RESTIC_REPOSITORY=s3:leak AWS_SESSION_TOKEN=token-leak
HOOK_SECRETS=1
run_hook "$1" post-install "$2"`, "x", p, hook)
	cmd.Env = append(os.Environ(),
		"RMM_PARAM_NAME=acme",
		"RMM_PARAM_SECRET_AWS_ACCESS_KEY_ID=AKIA-LEAK", "RMM_PARAM_SECRET_AWS_SECRET_ACCESS_KEY=s3-secret-leak",
		"RMM_PARAM_SECRET_RESTIC_PASSWORD=restic-leak", "RMM_PARAM_SECRET_BACKUP_SSH_KEY=ssh-leak",
		"RMM_PARAM_SECRET_AWS_SESSION_TOKEN=token-leak",
		"RMM_PARAM_SECRET_DB_PASSWORD=db-ok")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hook: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "seen: key= secret= pwfile= repo= ssh= pw= tok= region=app-region db=db-ok") {
		t.Fatalf("backup credentials reached the hook:\n%s", out)
	}
}

// Temporary S3 keys reach restic with their session token; a task marked
// for temporary keys that came without one stops before restic runs.
func TestResticSetupSessionToken(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "restic"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(extra ...string) string {
		cmd := exec.Command("bash", "-c", `source scripts/common.sh
if restic_setup; then echo "env: id=$AWS_ACCESS_KEY_ID tok=${AWS_SESSION_TOKEN:-}"; else echo setup-failed; fi`)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"),
			"RMM_PARAM_BACKUP_KIND=s3", "RMM_PARAM_BACKUP_REPO=s3:https://s3.example.test/b/r",
			"RMM_PARAM_SECRET_RESTIC_PASSWORD=pw", "RMM_PARAM_SECRET_AWS_ACCESS_KEY_ID=ASIATEMP",
			"RMM_PARAM_SECRET_AWS_SECRET_ACCESS_KEY=tempsecret")
		cmd.Env = append(cmd.Env, extra...)
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	if out := run("RMM_PARAM_BACKUP_S3_STS=1", "RMM_PARAM_SECRET_AWS_SESSION_TOKEN=tok123"); !strings.Contains(out, "env: id=ASIATEMP tok=tok123") {
		t.Fatalf("session token not exported:\n%s", out)
	}
	if out := run("RMM_PARAM_BACKUP_S3_STS=1"); !strings.Contains(out, "setup-failed") ||
		!strings.Contains(out, "no temporary S3 key") {
		t.Fatalf("sts task without a token went ahead:\n%s", out)
	}
	if out := run(); !strings.Contains(out, "env: id=ASIATEMP tok=") {
		t.Fatalf("static keys:\n%s", out)
	}
}

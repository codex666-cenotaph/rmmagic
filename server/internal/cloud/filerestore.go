package cloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Restoring single files and folders from a snapshot: browse it (one
// folder per snapshot_ls task), search it (snapshot_find), then restore a
// selection into the live tenant folder (file_restore), beside the
// originals or over them. The stack keeps running.

const (
	// MaxRestorePaths is how many items one file restore may take.
	MaxRestorePaths = 100
	maxRestorePath  = 1024
)

// Restore modes.
const (
	RestoreBeside    = "beside"
	RestoreOverwrite = "overwrite"
)

// managedTop are top-level entries of a tenant folder the deploy itself
// owns: a file restore never touches them (the scripts refuse them too).
var managedTop = map[string]bool{
	".env": true, "docker-compose.yml": true, "secrets": true,
	"rmmagic-tenant.json": true, "rmmagic-template.json": true,
}

// StampRe is the "Restored <stamp>" folder suffix: 2026-12-04 10.15.
var StampRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}\.\d{2}$`)

// InputError is a request the caller got wrong (an invalid path, mode or
// search term): the API answers it with 400.
type InputError struct{ Msg string }

func (e InputError) Error() string { return e.Msg }

func inputErr(format string, a ...any) error { return InputError{fmt.Sprintf(format, a...)} }

// ValidRestorePath reports whether p is a usable path relative to a tenant
// folder: no "."/".." segments, no leading "/" or "-", no backslashes or
// control characters.
func ValidRestorePath(p string) bool {
	if p == "" || len(p) > maxRestorePath || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "-") ||
		strings.ContainsRune(p, '\\') {
		return false
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return false
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// FileRestoreSpec is the template's file-restore hook and browser root
// for a tenant: from the spec it was deployed with, or, for a tenant
// deployed before file restores existed, from its template as it is now.
func FileRestoreSpec(ctx context.Context, tx pgx.Tx, t store.CloudTenant) (TemplateSpec, error) {
	spec, _, err := TenantSpec(ctx, tx, t, false)
	if err != nil {
		return spec, err
	}
	if spec.PostFileRestore == "" && spec.FileRoot == "" && t.TemplateID != nil {
		if cur, _, err := TenantSpec(ctx, tx, t, true); err == nil {
			spec.PostFileRestore, spec.FileRoot = cur.PostFileRestore, cur.FileRoot
		}
	}
	return spec, nil
}

// CleanRestorePaths validates and de-duplicates a selection. An item inside
// another selected folder is dropped (the folder brings it back). Paths
// under the template's backup excludes (a live database's files) can't be
// overwritten.
func CleanRestorePaths(in []string, mode string, spec TemplateSpec) ([]string, error) {
	if mode != RestoreBeside && mode != RestoreOverwrite {
		return nil, inputErr("mode must be beside or overwrite")
	}
	var paths []string
	seen := map[string]bool{}
	for _, p := range in {
		p = strings.Trim(p, "/")
		if !ValidRestorePath(p) {
			return nil, inputErr("%q is not a valid path inside the tenant", p)
		}
		top, _, _ := strings.Cut(p, "/")
		if managedTop[top] {
			return nil, inputErr("%s is managed by the deploy and can't be restored on its own", top)
		}
		if mode == RestoreOverwrite {
			for _, ex := range spec.BackupExcludes {
				if p == ex || strings.HasPrefix(p, ex+"/") || strings.HasPrefix(ex, p+"/") {
					return nil, inputErr("%s holds the live database files and can't be overwritten; restore it beside the original", ex)
				}
			}
		}
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return nil, inputErr("select at least one file or folder")
	}
	sort.Strings(paths)
	var out []string
outer:
	for _, p := range paths {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			if seen[d] {
				continue outer // inside a selected folder
			}
		}
		out = append(out, p)
	}
	if len(out) > MaxRestorePaths {
		return nil, inputErr("at most %d items at a time", MaxRestorePaths)
	}
	return out, nil
}

// ErrNotRestorable: the backup record isn't a snapshot this tenant can be
// restored from.
var ErrNotRestorable = errors.New("that backup can't be restored (not a completed snapshot of this tenant, or pruned)")

// snapshotParams are the restic parameters to read one of a tenant's
// snapshots on its current server.
func snapshotParams(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, t store.CloudTenant,
	snap store.CloudBackup) (map[string]string, store.CloudServer, error) {
	if snap.CloudTenantID == nil || *snap.CloudTenantID != t.ID || snap.Kind != "backup" ||
		snap.Status != "succeeded" || snap.Pruned || snap.SnapshotID == nil || snap.DestinationID == nil {
		return nil, store.CloudServer{}, ErrNotRestorable
	}
	d, err := store.GetBackupDestination(ctx, tx, *snap.DestinationID)
	if err != nil {
		return nil, store.CloudServer{}, err
	}
	dsec, err := OpenDestSecrets(box, tenantID, d.ID, d.SecretsSealed)
	if err != nil {
		return nil, store.CloudServer{}, err
	}
	srv, err := store.GetCloudServer(ctx, tx, t.ServerID)
	if err != nil {
		return nil, store.CloudServer{}, err
	}
	p, err := DestParams(d, dsec, RepoName(t))
	if err != nil {
		return nil, store.CloudServer{}, err
	}
	p["SNAPSHOT"] = *snap.SnapshotID
	p["HOST_TAG"] = t.ID.String()
	p["NAME"] = t.Name
	p["DATA_PATH"] = t.DataPath
	return p, srv, nil
}

// StartSnapshotList lists one folder of a snapshot. rel is relative to the
// tenant folder; nil opens the template's browser root (falling back to
// the tenant folder when the snapshot doesn't have it).
func StartSnapshotList(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, t store.CloudTenant,
	snap store.CloudBackup, rel *string, createdBy *uuid.UUID) (Task, error) {
	p, srv, err := snapshotParams(ctx, tx, box, tenantID, t, snap)
	if err != nil {
		return Task{}, err
	}
	if rel == nil {
		spec, err := FileRestoreSpec(ctx, tx, t)
		if err != nil {
			return Task{}, err
		}
		p["REL"] = spec.FileRoot
		p["FALLBACK_ROOT"] = "1"
	} else {
		r := strings.Trim(*rel, "/")
		if r != "" && !ValidRestorePath(r) {
			return Task{}, inputErr("%q is not a valid path inside the tenant", r)
		}
		p["REL"] = r
	}
	return CreateTask(ctx, tx, tenantID, srv, &t.ID, ActionSnapshotList, p, createdBy, 0)
}

// StartSnapshotFind searches a snapshot for names containing query.
func StartSnapshotFind(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, t store.CloudTenant,
	snap store.CloudBackup, query string, createdBy *uuid.UUID) (Task, error) {
	query = strings.TrimSpace(query)
	if n := len([]rune(query)); n < 2 || n > 100 || strings.ContainsAny(query, `*?[]\/`) ||
		strings.IndexFunc(query, unicode.IsControl) >= 0 {
		return Task{}, inputErr("search for 2 to 100 characters of a name (no * ? [ ] / or \\)")
	}
	p, srv, err := snapshotParams(ctx, tx, box, tenantID, t, snap)
	if err != nil {
		return Task{}, err
	}
	p["QUERY"] = query
	return CreateTask(ctx, tx, tenantID, srv, &t.ID, ActionSnapshotFind, p, createdBy, 0)
}

// StartFileRestore queues the restore of paths from a snapshot into the
// live tenant folder and records it next to the tenant's backups. The
// tenant's status is left alone: its stack keeps running.
func StartFileRestore(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, t store.CloudTenant,
	snap store.CloudBackup, paths []string, mode, stamp string, createdBy *uuid.UUID) (Task, error) {
	spec, err := FileRestoreSpec(ctx, tx, t)
	if err != nil {
		return Task{}, err
	}
	clean, err := CleanRestorePaths(paths, mode, spec)
	if err != nil {
		return Task{}, err
	}
	if stamp == "" {
		stamp = time.Now().UTC().Format("2006-01-02 15.04")
	}
	if !StampRe.MatchString(stamp) {
		return Task{}, inputErr("stamp must look like 2026-12-04 10.15")
	}
	p, srv, err := snapshotParams(ctx, tx, box, tenantID, t, snap)
	if err != nil {
		return Task{}, err
	}
	p["PATHS"] = strings.Join(clean, "\n")
	p["MODE"] = mode
	p["STAMP"] = stamp
	if strings.TrimSpace(spec.PostFileRestore) != "" {
		p["POST_FILE_RESTORE_B64"] = base64.StdEncoding.EncodeToString([]byte(spec.PostFileRestore))
	}
	task, err := CreateTask(ctx, tx, tenantID, srv, &t.ID, ActionFileRestore, p, createdBy, 0)
	if err != nil {
		return Task{}, err
	}
	_, err = store.InsertCloudBackup(ctx, tx, tenantID, store.CloudBackup{
		CloudTenantID: &t.ID, TenantName: t.Name, PolicyID: t.BackupPolicyID, DestinationID: snap.DestinationID,
		ServerID: &srv.ID, JobID: &task.JobID, Kind: "file_restore", Trigger: "manual",
		SourceSnapshot: snap.SnapshotID, Paths: clean, RestoreMode: &mode,
	})
	return task, err
}

// SnapshotEntry is one file or folder of a snapshot, as the browser shows
// it. Path is relative to the tenant folder.
type SnapshotEntry struct {
	Name  string     `json:"name"`
	Path  string     `json:"path"`
	Type  string     `json:"type"` // dir, file, symlink, ...
	Size  int64      `json:"size"`
	MTime *time.Time `json:"mtime,omitempty"`
}

// snapshotEntry decodes a restic JSON node (trailing text after the
// object, as left by splitting `find` output, is ignored) and makes its
// path relative to the snapshot's root src.
func snapshotEntry(raw, src string) (SnapshotEntry, bool) {
	var n struct {
		Name  string    `json:"name"`
		Type  string    `json:"type"`
		Path  string    `json:"path"`
		Size  int64     `json:"size"`
		MTime time.Time `json:"mtime"`
	}
	if err := json.NewDecoder(strings.NewReader(raw)).Decode(&n); err != nil || n.Path == "" {
		return SnapshotEntry{}, false
	}
	rel, ok := strings.CutPrefix(n.Path, strings.TrimRight(src, "/")+"/")
	if !ok || !ValidRestorePath(rel) {
		return SnapshotEntry{}, false
	}
	e := SnapshotEntry{Name: path.Base(rel), Path: rel, Type: n.Type, Size: n.Size}
	if !n.MTime.IsZero() {
		mt := n.MTime.UTC()
		e.MTime = &mt
	}
	return e, true
}

func sortEntries(es []SnapshotEntry) {
	sort.SliceStable(es, func(i, j int) bool {
		if (es[i].Type == "dir") != (es[j].Type == "dir") {
			return es[i].Type == "dir"
		}
		return strings.ToLower(es[i].Path) < strings.ToLower(es[j].Path)
	})
}

// snapshotListResult: the folder's direct children, folders first.
func snapshotListResult(t store.CloudTask, ok bool, kvs []KV, out string) any {
	src, _ := firstValue(kvs, "src")
	listed, _ := firstValue(kvs, "listed")
	entries := []SnapshotEntry{}
	for _, raw := range allValues(kvs, "node") {
		e, valid := snapshotEntry(raw, src)
		if !valid {
			continue
		}
		if parent := path.Dir(e.Path); (listed == "" && parent != ".") || (listed != "" && parent != listed) {
			continue
		}
		entries = append(entries, e)
	}
	sortEntries(entries)
	_, truncated := firstValue(kvs, "truncated")
	return map[string]any{"ok": ok, "path": listed, "entries": entries, "truncated": truncated,
		"error": errIf(!ok, t.Status, out)}
}

// snapshotFindResult: the matches, folders first.
func snapshotFindResult(t store.CloudTask, ok bool, kvs []KV, out string) any {
	var p struct {
		Query string `json:"QUERY"`
	}
	_ = json.Unmarshal(t.Parameters, &p)
	src, _ := firstValue(kvs, "src")
	matches := []SnapshotEntry{}
	for _, raw := range allValues(kvs, "match") {
		if e, valid := snapshotEntry(raw, src); valid {
			matches = append(matches, e)
		}
	}
	sortEntries(matches)
	_, truncated := firstValue(kvs, "truncated")
	return map[string]any{"ok": ok, "query": p.Query, "matches": matches, "truncated": truncated,
		"error": errIf(!ok, t.Status, out)}
}

// applyFileRestore finishes the file restore's record: where the items
// ended up, and a warning when some were missing or the hook failed.
func applyFileRestore(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool, kvs []KV, out string) (any, error) {
	b, err := store.GetCloudBackupByJob(ctx, tx, t.JobID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ok = ok && strings.Contains(out, "FILE_RESTORE_OK")
	r := store.CloudBackupResult{OK: ok}
	if restored := allValues(kvs, "restored_path"); len(restored) > 0 {
		r.Paths = restored
	}
	var msg string
	if !ok {
		msg = errorSummary(t.Status, out)
		if why, has := firstValue(kvs, "restic_error"); has && why != "" {
			msg += " (" + why + ")"
		}
	} else {
		var notes []string
		if n, has := firstValue(kvs, "missing"); has && n != "0" {
			notes = append(notes, n+" selected item(s) were not in the snapshot")
		}
		if h, _ := firstValue(kvs, "post_file_restore"); h == "failed" {
			notes = append(notes, "the template's post-file-restore hook failed (see the task log)")
		}
		msg = strings.Join(notes, "; ")
	}
	if msg != "" {
		r.Error = &msg
	}
	if err := store.FinishCloudBackup(ctx, tx, b.ID, r); err != nil {
		return nil, err
	}
	return map[string]any{"ok": ok, "paths": r.Paths, "error": r.Error}, nil
}

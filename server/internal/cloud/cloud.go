// Package cloud is the CloudManager integration: customer environment
// stacks (Docker Compose, deployed from environment templates) hosted on
// RMM-managed servers.
//
// The standalone CloudManager drove its servers over SSH. Here every
// host-side operation is a "cloud task": a server-built bash script
// delivered as a job (kind 'cloud_task') through the normal agent
// pipeline — offline queueing, idempotent redelivery, output capture —
// and run by the device's RMM agent as root. Inputs travel only as job
// parameters (RMM_PARAM_* environment variables), never spliced into the
// script text. Results come back as "CM:key=value" lines in the job
// output and are applied by ApplyResult when the job completes.
package cloud

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

//go:embed scripts/*.sh
var scriptFS embed.FS

// Actions a cloud task can perform.
const (
	ActionProbe       = "probe"
	ActionBrowse      = "browse"
	ActionHealth      = "health"
	ActionCleanup     = "cleanup"
	ActionProvision   = "provision"
	ActionStart       = "start"
	ActionStop        = "stop"
	ActionDeprovision = "deprovision"

	// Migration (move / copy to another server), see migrate.go.
	ActionMigratePrepare      = "migrate_prepare"       // target
	ActionMigrateSync         = "migrate_sync"          // source, live pass
	ActionMigrateFinal        = "migrate_final"         // source, freeze + delta
	ActionMigrateFinalize     = "migrate_finalize"      // target, deploy + start
	ActionMigrateRollback     = "migrate_rollback"      // source, start again
	ActionMigrateRevoke       = "migrate_revoke"        // target, drop key (+ partial copy)
	ActionMigrateRemoveSource = "migrate_remove_source" // source, delete old stack

	// Backups, see backup.go.
	ActionBackup      = "backup"
	ActionBackupCheck = "backup_check"
	ActionRestore     = "restore"
	// Single files/folders: list or search a snapshot, restore a selection
	// into the live stack.
	ActionSnapshotList = "snapshot_ls"
	ActionSnapshotFind = "snapshot_find"
	ActionFileRestore  = "file_restore"

	// Images and manifests, see images.go.
	ActionUpgrade  = "upgrade"  // redeploy on the template's current version
	ActionManifest = "manifest" // (re)write the tenant's manifest
	ActionDiscover = "discover" // find stacks on a server's disk

	// Cluster proxies, see proxy.go.
	ActionProxySync   = "proxy_sync"   // proxy server: (re)start Caddy with a new config
	ActionReconfigure = "reconfigure"  // push new URLs/host names into a running stack
	ActionProxyRemove = "proxy_remove" // former proxy server: remove Caddy and keepalived
)

type actionSpec struct {
	files    []string
	timeoutS int
	expiry   time.Duration
}

var actions = map[string]actionSpec{
	ActionProbe:       {[]string{"probe.sh"}, 60, time.Hour},
	ActionBrowse:      {[]string{"browse.sh"}, 30, 5 * time.Minute},
	ActionHealth:      {[]string{"health.sh"}, 180, 10 * time.Minute},
	ActionCleanup:     {[]string{"cleanup.sh"}, 900, 24 * time.Hour},
	ActionProvision:   {[]string{"provision.sh"}, 2400, 24 * time.Hour},
	ActionStart:       {[]string{"lifecycle.sh"}, 300, 24 * time.Hour},
	ActionStop:        {[]string{"lifecycle.sh"}, 300, 24 * time.Hour},
	ActionDeprovision: {[]string{"deprovision.sh"}, 900, 24 * time.Hour},

	ActionMigratePrepare:      {[]string{"migrate_prepare.sh"}, 1800, 24 * time.Hour},
	ActionMigrateSync:         {[]string{"migrate_sync.sh"}, 86400, 24 * time.Hour},
	ActionMigrateFinal:        {[]string{"migrate_sync.sh"}, 86400, 24 * time.Hour},
	ActionMigrateFinalize:     {[]string{"provision.sh"}, 2400, 24 * time.Hour},
	ActionMigrateRollback:     {[]string{"lifecycle.sh"}, 300, 7 * 24 * time.Hour},
	ActionMigrateRevoke:       {[]string{"migrate_revoke.sh"}, 900, 7 * 24 * time.Hour},
	ActionMigrateRemoveSource: {[]string{"deprovision.sh"}, 900, 7 * 24 * time.Hour},

	ActionBackup:      {[]string{"backup.sh"}, 6 * 3600, 6 * time.Hour},
	ActionBackupCheck: {[]string{"backup_check.sh"}, 300, time.Hour},
	ActionRestore:     {[]string{"restore.sh", "provision.sh"}, 6 * 3600, 24 * time.Hour},

	ActionSnapshotList: {[]string{"snapshot_ls.sh"}, 180, 10 * time.Minute},
	ActionSnapshotFind: {[]string{"snapshot_find.sh"}, 600, 10 * time.Minute},
	ActionFileRestore:  {[]string{"file_restore.sh"}, 6 * 3600, 24 * time.Hour},

	ActionUpgrade:  {[]string{"provision.sh"}, 3600, 24 * time.Hour},
	ActionManifest: {[]string{"manifest.sh"}, 120, time.Hour},
	ActionDiscover: {[]string{"discover.sh"}, 300, time.Hour},

	ActionProxySync:   {[]string{"proxy_sync.sh"}, 1500, time.Hour}, // may build the image
	ActionReconfigure: {[]string{"reconfigure.sh"}, 900, time.Hour},
	ActionProxyRemove: {[]string{"proxy_remove.sh"}, 120, 24 * time.Hour},

	ActionFirewallSync: {[]string{"firewall_sync.sh"}, 300, time.Hour},
}

// Script returns the full script body for an action: the shared prelude
// followed by the action's script(s).
func Script(action string) (string, error) {
	spec, ok := actions[action]
	if !ok {
		return "", fmt.Errorf("unknown cloud action %q", action)
	}
	common, err := scriptFS.ReadFile("scripts/common.sh")
	if err != nil {
		return "", err
	}
	out := "#!/usr/bin/env bash\n" + string(common)
	for _, f := range spec.files {
		body, err := scriptFS.ReadFile("scripts/" + f)
		if err != nil {
			return "", err
		}
		out += "\n" + string(body)
	}
	return out, nil
}

// Task is a created cloud task, ready for delivery.
type Task struct {
	JobID     uuid.UUID
	DeviceID  uuid.UUID
	CommandID string
}

var (
	ErrServerUnavailable = errors.New("the server's device is decommissioned")
	ErrUnsupportedOS     = errors.New("cloud servers must run Linux")
)

// CreateTask creates the job + cloud_tasks row for one operation on a
// server. expiry overrides the action's default queue window when > 0.
func CreateTask(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, srv store.CloudServer,
	cloudTenantID *uuid.UUID, action string, params map[string]string,
	createdBy *uuid.UUID, expiry time.Duration) (Task, error) {
	if srv.DeviceStatus != "active" {
		return Task{}, ErrServerUnavailable
	}
	if srv.DeviceOS != "linux" {
		return Task{}, ErrUnsupportedOS
	}
	spec, ok := actions[action]
	if !ok {
		return Task{}, fmt.Errorf("unknown cloud action %q", action)
	}
	body, err := Script(action)
	if err != nil {
		return Task{}, err
	}
	if params == nil {
		params = map[string]string{}
	}
	switch action {
	case ActionStart, ActionStop:
		params["OP"] = action
	case ActionMigrateRollback:
		params["OP"] = ActionStart
	case ActionMigrateSync:
		if params["MODE"] == "" { // pre-flight tests pass MODE=test
			params["MODE"] = "live"
		}
	case ActionMigrateFinal:
		params["MODE"] = "final"
	}
	// Bounds the transient unit a sandboxed agent re-runs the task in.
	params["CM_RUNTIME_S"] = fmt.Sprint(spec.timeoutS)
	raw, err := json.Marshal(params)
	if err != nil {
		return Task{}, err
	}
	if expiry <= 0 {
		expiry = spec.expiry
	}
	jobID, commandID, err := store.CreateCloudTaskJob(ctx, tx, tenantID, srv.DeviceID, createdBy,
		spec.timeoutS, time.Now().Add(expiry), raw, body)
	if err != nil {
		return Task{}, err
	}
	if err := store.InsertCloudTask(ctx, tx, tenantID, jobID, srv.ID, cloudTenantID, action); err != nil {
		return Task{}, err
	}
	return Task{JobID: jobID, DeviceID: srv.DeviceID, CommandID: commandID}, nil
}

// --- validation ---

var (
	SlugRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,40}$`)
	PathRe   = regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`)
	HostRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
	ImageRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9./:@_-]{0,254}$`)
	EmailRe  = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)
	BrowseRe = regexp.MustCompile(`^/[^\x00-\x1f]*$`)
)

// ValidDataRoot accepts absolute paths below / with safe characters and
// no "..": the data root ends up in rm -rf on the server.
func ValidDataRoot(p string) bool {
	if !PathRe.MatchString(p) || strings.Contains(p, "..") {
		return false
	}
	p = strings.TrimRight(p, "/")
	return strings.Count(p, "/") >= 1 && p != ""
}

// CleanPath trims a trailing slash (but keeps "/").
func CleanPath(p string) string {
	if len(p) > 1 {
		return strings.TrimRight(p, "/")
	}
	return p
}

// --- secrets ---

// Secrets are a tenant's secret values by template variable key
// (generated secrets and password inputs), sealed at rest with the server
// master key and sent to the agent only inside deploy tasks.
type Secrets map[string]string

func secretsAD(tenantID, cloudTenantID uuid.UUID) []byte {
	return []byte("cloud-tenant-secrets:" + tenantID.String() + ":" + cloudTenantID.String())
}

func SealSecrets(box *secrets.Box, tenantID, cloudTenantID uuid.UUID, s Secrets) ([]byte, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return box.Seal(raw, secretsAD(tenantID, cloudTenantID))
}

// OpenSecrets unseals a tenant's secrets. Tenants created before the
// template library sealed {db_password, admin_password, jwt_secret}; those
// map onto the built-in template's keys (see legacySecrets).
func OpenSecrets(box *secrets.Box, tenantID, cloudTenantID uuid.UUID, sealed []byte) (Secrets, error) {
	raw, err := box.Open(sealed, secretsAD(tenantID, cloudTenantID))
	if err != nil {
		return nil, err
	}
	s := Secrets{}
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	return legacySecrets(s), nil
}

// legacySecrets maps pre-template secret names onto the built-in
// Nextcloud template's keys: the sealed {db_password, admin_password,
// jwt_secret} (the database root password was the database password +
// "root"), and the file / .env names a stack on disk used
// (NC_ADMIN_PASSWORD, OO_JWT_SECRET).
func legacySecrets(s Secrets) Secrets {
	if db, ok := s["db_password"]; ok {
		return Secrets{
			"DB_PASSWORD":      db,
			"DB_ROOT_PASSWORD": db + "root",
			"ADMIN_PASSWORD":   s["admin_password"],
			"JWT_SECRET":       s["jwt_secret"],
		}
	}
	rename := map[string]string{"NC_ADMIN_PASSWORD": "ADMIN_PASSWORD", "OO_JWT_SECRET": "JWT_SECRET"}
	for from, to := range rename {
		if v, ok := s[from]; ok {
			if s[to] == "" {
				s[to] = v
			}
			delete(s, from)
		}
	}
	return s
}

const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// RandomPassword returns an alphanumeric secret from crypto/rand.
func RandomPassword(n int) (string, error) {
	b := make([]byte, n)
	max := big.NewInt(int64(len(alnum)))
	for i := range b {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b[i] = alnum[v.Int64()]
	}
	return string(b), nil
}

// DataRootFor resolves a server's effective tenant data root.
func DataRootFor(srv store.CloudServer, set store.CloudSettings) string {
	if srv.DataRoot != nil && *srv.DataRoot != "" {
		return CleanPath(*srv.DataRoot)
	}
	return CleanPath(set.TenantDataRoot)
}

// RedactParams hides SECRET_* values for API output.
func RedactParams(raw json.RawMessage) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	changed := false
	for k := range m {
		if strings.HasPrefix(k, "SECRET_") {
			m[k] = "••••••"
			changed = true
		}
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(m)
	if err != nil {
		return json.RawMessage("{}")
	}
	return out
}

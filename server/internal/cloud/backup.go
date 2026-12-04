package cloud

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Backups: restic, run by the agent of the tenant's current server, into a
// per-tenant repository on a destination configured in CloudManager
// settings. Because the repository and the snapshot "host" are keyed by
// the tenant (not the server), a tenant's history continues after a move.

// Destination kinds.
const (
	DestLocal = "local" // a path on the server (local disk, NFS/SMB mount)
	DestSFTP  = "sftp"  // SFTP server, key-authenticated
	DestS3    = "s3"    // S3-compatible object storage
)

// DestConfig is a destination's non-secret location.
type DestConfig struct {
	Path     string `json:"path,omitempty"`     // local, sftp
	Host     string `json:"host,omitempty"`     // sftp
	Port     int    `json:"port,omitempty"`     // sftp
	User     string `json:"user,omitempty"`     // sftp
	Endpoint string `json:"endpoint,omitempty"` // s3, e.g. https://s3.eu-central-1.amazonaws.com
	Bucket   string `json:"bucket,omitempty"`   // s3
	Prefix   string `json:"prefix,omitempty"`   // s3
	Region   string `json:"region,omitempty"`   // s3
	// s3: "sts" sends servers only temporary keys (STS AssumeRole, minted
	// by the RMM server when a task is sent); "" or "static" sends the
	// stored access key itself.
	Credentials  string `json:"credentials,omitempty"`
	STSEndpoint  string `json:"sts_endpoint,omitempty"`  // "" = derived from Endpoint
	RoleARN      string `json:"role_arn,omitempty"`      // required by AWS
	SessionHours int    `json:"session_hours,omitempty"` // 1-12, default 1
	PublicKey    string `json:"public_key,omitempty"`
}

// DestSecrets are sealed at rest and sent to agents only as SECRET_*
// task parameters (scrubbed once the task is applied).
type DestSecrets struct {
	RepoPassword string `json:"repo_password"`
	SSHKey       string `json:"ssh_key,omitempty"`
	S3AccessKey  string `json:"s3_access_key,omitempty"`
	S3SecretKey  string `json:"s3_secret_key,omitempty"`
}

func destAD(tenantID, destID uuid.UUID) []byte {
	return []byte("cloud-backup-dest:" + tenantID.String() + ":" + destID.String())
}

func SealDestSecrets(box *secrets.Box, tenantID, destID uuid.UUID, s DestSecrets) ([]byte, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return box.Seal(raw, destAD(tenantID, destID))
}

func OpenDestSecrets(box *secrets.Box, tenantID, destID uuid.UUID, sealed []byte) (DestSecrets, error) {
	var s DestSecrets
	if box == nil {
		return s, errors.New("master key not available")
	}
	raw, err := box.Open(sealed, destAD(tenantID, destID))
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(raw, &s)
	return s, err
}

var (
	userRe     = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)
	endpointRe = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?$`)
	bucketRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,62}$`)
	prefixRe   = regexp.MustCompile(`^[A-Za-z0-9._/-]{0,200}$`)
	regionRe   = regexp.MustCompile(`^[a-z0-9-]{0,40}$`)
	keyCharsRe = regexp.MustCompile(`^[A-Za-z0-9+/=]{16,200}$`)
	roleARNRe  = regexp.MustCompile(`^arn:[A-Za-z0-9-]+:iam::[0-9]{0,12}:role/[A-Za-z0-9+=,.@_/-]{1,512}$`)
)

// ValidateDest normalizes and checks a destination; returns a message.
func ValidateDest(kind string, c *DestConfig) string {
	c.Path = CleanPath(strings.TrimSpace(c.Path))
	c.Host = strings.TrimSpace(c.Host)
	c.User = strings.TrimSpace(c.User)
	c.Endpoint = strings.TrimRight(strings.TrimSpace(c.Endpoint), "/")
	c.Bucket = strings.TrimSpace(c.Bucket)
	c.Prefix = strings.Trim(strings.TrimSpace(c.Prefix), "/")
	c.Region = strings.TrimSpace(c.Region)
	switch kind {
	case DestLocal:
		if !ValidDataRoot(c.Path) {
			return "path must be an absolute folder like /mnt/backups"
		}
		*c = DestConfig{Path: c.Path}
	case DestSFTP:
		if !ValidDataRoot(c.Path) {
			return "path must be an absolute folder on the SFTP server, like /backups"
		}
		if !HostRe.MatchString(c.Host) {
			return "host must be a hostname or IPv4 address"
		}
		if c.Port == 0 {
			c.Port = 22
		}
		if c.Port < 1 || c.Port > 65535 {
			return "port must be 1-65535"
		}
		if !userRe.MatchString(c.User) {
			return "user must be a plain login name"
		}
		*c = DestConfig{Path: c.Path, Host: c.Host, Port: c.Port, User: c.User, PublicKey: c.PublicKey}
	case DestS3:
		if c.Endpoint == "" {
			c.Endpoint = "https://s3.amazonaws.com"
		}
		if !endpointRe.MatchString(c.Endpoint) {
			return "endpoint must be a URL like https://s3.eu-central-1.amazonaws.com"
		}
		if !bucketRe.MatchString(c.Bucket) {
			return "bucket must be a valid bucket name"
		}
		if !prefixRe.MatchString(c.Prefix) || strings.Contains(c.Prefix, "..") {
			return "prefix may only contain letters, digits, . _ - /"
		}
		if !regionRe.MatchString(c.Region) {
			return "region must look like eu-central-1"
		}
		out := DestConfig{Endpoint: c.Endpoint, Bucket: c.Bucket, Prefix: c.Prefix, Region: c.Region}
		switch strings.TrimSpace(c.Credentials) {
		case "", CredsStatic:
		case CredsSTS:
			out.Credentials = CredsSTS
			out.STSEndpoint = strings.TrimRight(strings.TrimSpace(c.STSEndpoint), "/")
			if out.STSEndpoint != "" && !endpointRe.MatchString(out.STSEndpoint) {
				return "STS endpoint must be a URL like https://sts.eu-central-1.amazonaws.com"
			}
			out.RoleARN = strings.TrimSpace(c.RoleARN)
			if out.RoleARN != "" && !roleARNRe.MatchString(out.RoleARN) {
				return "role ARN must look like arn:aws:iam::123456789012:role/rmmagic-backup"
			}
			if out.RoleARN == "" && isAWS(out.STSURL()) {
				return "AWS needs a role ARN to issue temporary keys"
			}
			out.SessionHours = c.SessionHours
			if out.SessionHours == 0 {
				out.SessionHours = 1
			}
			if out.SessionHours < 1 || out.SessionHours > 12 {
				return "temporary keys can be valid for 1 to 12 hours"
			}
		default:
			return "credentials must be static or sts"
		}
		*c = out
	default:
		return "kind must be local, sftp or s3"
	}
	return ""
}

// Describe is a one-line, non-secret label of a destination's location.
func (c DestConfig) Describe(kind string) string {
	switch kind {
	case DestSFTP:
		return fmt.Sprintf("sftp://%s@%s:%d%s", c.User, c.Host, c.Port, c.Path)
	case DestS3:
		p := c.Endpoint + "/" + c.Bucket
		if c.Prefix != "" {
			p += "/" + c.Prefix
		}
		return p
	}
	return c.Path
}

// repoFor is the restic repository string for a repository name.
func repoFor(kind string, c DestConfig, name string) string {
	switch kind {
	case DestSFTP:
		return fmt.Sprintf("sftp:%s@%s:%s/%s", c.User, c.Host, c.Path, name)
	case DestS3:
		p := c.Endpoint + "/" + c.Bucket
		if c.Prefix != "" {
			p += "/" + c.Prefix
		}
		return "s3:" + p + "/" + name
	}
	return c.Path + "/" + name
}

// RepoName is a tenant's repository: its slug plus an ID prefix, so a
// later tenant reusing the slug never shares history.
func RepoName(t store.CloudTenant) string {
	return t.Name + "-" + t.ID.String()[:8]
}

// CheckRepoName is the small repository reachability checks open.
const CheckRepoName = ".rmmagic-reachability"

// DestParams are the restic task parameters for one repository.
func DestParams(d store.BackupDestination, sec DestSecrets, repoName string) (map[string]string, error) {
	var c DestConfig
	if err := json.Unmarshal(d.Config, &c); err != nil {
		return nil, err
	}
	p := map[string]string{
		"BACKUP_KIND":            d.Kind,
		"BACKUP_REPO":            repoFor(d.Kind, c, repoName),
		"BACKUP_DEST_ID":         d.ID.String(),
		"SECRET_RESTIC_PASSWORD": sec.RepoPassword,
	}
	switch d.Kind {
	case DestSFTP:
		p["BACKUP_SSH_TARGET"] = c.User + "@" + c.Host
		p["BACKUP_SSH_PORT"] = fmt.Sprint(c.Port)
		p["SECRET_BACKUP_SSH_KEY"] = sec.SSHKey
	case DestS3:
		p["BACKUP_S3_REGION"] = c.Region
		if c.Credentials == CredsSTS {
			// Minted when the task is sent (InjectSendSecrets), never stored.
			p[STSParam] = "1"
			p["BACKUP_REPO_NAME"] = repoName
		} else {
			p["SECRET_AWS_ACCESS_KEY_ID"] = sec.S3AccessKey
			p["SECRET_AWS_SECRET_ACCESS_KEY"] = sec.S3SecretKey
		}
	}
	return p, nil
}

// BackupParams are the parameters of a tenant's backup task.
func BackupParams(t store.CloudTenant, spec TemplateSpec, pol store.BackupPolicy, d store.BackupDestination, sec DestSecrets) (map[string]string, error) {
	p, err := DestParams(d, sec, RepoName(t))
	if err != nil {
		return nil, err
	}
	// The template's consistency hooks for a running stack.
	if strings.TrimSpace(spec.PreBackup) != "" {
		p["PRE_BACKUP_B64"] = base64.StdEncoding.EncodeToString([]byte(spec.PreBackup))
	}
	if strings.TrimSpace(spec.PostBackup) != "" {
		p["POST_BACKUP_B64"] = base64.StdEncoding.EncodeToString([]byte(spec.PostBackup))
	}
	p["BACKUP_EXCLUDES"] = strings.Join(spec.BackupExcludes, " ")
	p["NAME"] = t.Name
	p["DATA_PATH"] = t.DataPath
	p["HOST_TAG"] = t.ID.String()
	p["KEEP_LAST"] = fmt.Sprint(pol.KeepLast)
	p["KEEP_DAILY"] = fmt.Sprint(pol.KeepDaily)
	p["KEEP_WEEKLY"] = fmt.Sprint(pol.KeepWeekly)
	p["KEEP_MONTHLY"] = fmt.Sprint(pol.KeepMonthly)
	return p, nil
}

// BackupDue reports whether a tenant's policy calls for a backup now.
// Interval is counted from the last scheduled attempt (failed ones too, so
// a broken destination isn't hammered; manual runs don't count); with
// run_at_hour the run waits for that UTC hour.
func BackupDue(pol store.BackupPolicy, last *time.Time, now time.Time) bool {
	interval := time.Duration(pol.IntervalHours) * time.Hour
	if pol.RunAtHour != nil && pol.IntervalHours >= 24 {
		if now.UTC().Hour() != *pol.RunAtHour {
			return false
		}
		// Within the hour, allow an hour of slack so a daily run at 02:00
		// that started at 02:10 yesterday still runs at 02:00 today.
		return last == nil || now.Sub(*last) >= interval-time.Hour
	}
	return last == nil || now.Sub(*last) >= interval
}

// OnlineWindow: a server whose agent hasn't been heard from in this long
// counts as offline, and gets no scheduled work.
const OnlineWindow = 90 * time.Second

// NextBackupAt is when BackupDue first turns true at or after now: the
// time the scheduler will queue the next backup, if nothing else holds
// it up.
func NextBackupAt(pol store.BackupPolicy, last *time.Time, now time.Time) time.Time {
	interval := time.Duration(pol.IntervalHours) * time.Hour
	if pol.RunAtHour != nil && pol.IntervalHours >= 24 {
		base := now.UTC()
		if last != nil && last.Add(interval-time.Hour).After(base) {
			base = last.Add(interval - time.Hour).UTC()
		}
		if base.Hour() == *pol.RunAtHour {
			return base
		}
		c := time.Date(base.Year(), base.Month(), base.Day(), *pol.RunAtHour, 0, 0, 0, time.UTC)
		if c.Before(base) {
			c = c.AddDate(0, 0, 1)
		}
		return c
	}
	if last == nil || !last.Add(interval).After(now) {
		return now
	}
	return last.Add(interval)
}

// BackupScheduleInfo says when a tenant's next scheduled backup runs, or what
// holds it up. NextAt is nil when no backup is scheduled at all.
type BackupScheduleInfo struct {
	NextAt  *time.Time `json:"next_at"`
	Waiting string     `json:"waiting,omitempty"`
}

// ScheduleInfo explains the scheduler's view of one tenant, using the
// same rules as the worker.
func ScheduleInfo(ctx context.Context, tx pgx.Tx, t store.CloudTenant, srv store.CloudServer, now time.Time) (BackupScheduleInfo, error) {
	if t.BackupPolicyID == nil {
		return BackupScheduleInfo{Waiting: "no backup policy assigned"}, nil
	}
	pol, err := store.GetBackupPolicy(ctx, tx, *t.BackupPolicyID)
	if err != nil {
		return BackupScheduleInfo{}, err
	}
	if !pol.Enabled {
		return BackupScheduleInfo{Waiting: "the policy is paused"}, nil
	}
	last, running, err := store.LastCloudBackupAttempt(ctx, tx, t.ID)
	if err != nil {
		return BackupScheduleInfo{}, err
	}
	next := NextBackupAt(pol, last, now)
	info := BackupScheduleInfo{NextAt: &next}
	switch {
	case running:
		info.Waiting = "a backup or restore is running"
	case t.Status != "running" && t.Status != "stopped":
		info.Waiting = "the tenant is " + t.Status + "; only running or stopped tenants are backed up"
	case srv.DeviceStatus != "active" || srv.DeviceLastSeen == nil || now.Sub(*srv.DeviceLastSeen) > OnlineWindow:
		info.Waiting = "the server " + srv.Name + " is offline"
	}
	return info, nil
}

// NewSSHKey makes an ed25519 key pair: the private key in OpenSSH PEM form
// and the public key as an authorized_keys line (without comment).
func NewSSHKey() (priv, pub string, err error) {
	pk, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	blk, err := ssh.MarshalPrivateKey(sk, "")
	if err != nil {
		return "", "", err
	}
	sp, err := ssh.NewPublicKey(pk)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(blk)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))), nil
}

// PublicKeyOf derives the authorized_keys line of a pasted private key.
func PublicKeyOf(privPEM string) (string, error) {
	signer, err := ssh.ParsePrivateKey([]byte(privPEM))
	if err != nil {
		return "", errors.New("the SSH key is not a valid unencrypted private key")
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))), nil
}

// validHostKey accepts "ssh-ed25519 AAAA..." as reported by prepare.
func validHostKey(k string) bool {
	f := strings.Fields(k)
	return len(f) == 2 && f[0] == "ssh-ed25519" && keyCharsRe.MatchString(f[1])
}

// ErrNoBackupPolicy: the tenant has no backup policy assigned.
var ErrNoBackupPolicy = errors.New("the tenant has no backup policy")

// StartBackup queues a backup of a tenant under its policy, on its current
// server, and records the run.
func StartBackup(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID, cloudTenantID uuid.UUID,
	createdBy *uuid.UUID, trigger string) (Task, error) {
	t, err := store.GetCloudTenantForUpdate(ctx, tx, cloudTenantID)
	if err != nil {
		return Task{}, err
	}
	if t.BackupPolicyID == nil {
		return Task{}, ErrNoBackupPolicy
	}
	pol, err := store.GetBackupPolicy(ctx, tx, *t.BackupPolicyID)
	if err != nil {
		return Task{}, err
	}
	d, err := store.GetBackupDestination(ctx, tx, pol.DestinationID)
	if err != nil {
		return Task{}, err
	}
	sec, err := OpenDestSecrets(box, tenantID, d.ID, d.SecretsSealed)
	if err != nil {
		return Task{}, err
	}
	srv, err := store.GetCloudServer(ctx, tx, t.ServerID)
	if err != nil {
		return Task{}, err
	}
	spec, _, err := TenantSpec(ctx, tx, t, false)
	if err != nil {
		return Task{}, err
	}
	params, err := BackupParams(t, spec, pol, d, sec)
	if err != nil {
		return Task{}, err
	}
	task, err := CreateTask(ctx, tx, tenantID, srv, &t.ID, ActionBackup, params, createdBy,
		time.Duration(pol.IntervalHours)*time.Hour)
	if err != nil {
		return Task{}, err
	}
	_, err = store.InsertCloudBackup(ctx, tx, tenantID, store.CloudBackup{
		CloudTenantID: &t.ID, TenantName: t.Name, PolicyID: &pol.ID, DestinationID: &d.ID,
		ServerID: &srv.ID, JobID: &task.JobID, Kind: "backup", Trigger: trigger,
	})
	return task, err
}

// StartRestore queues the restore of a snapshot over a tenant's stack on
// its current server: restic restore, then a redeploy for this server
// (ports, host, database load). The tenant goes to "restoring".
func StartRestore(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, t store.CloudTenant,
	snap store.CloudBackup, createdBy *uuid.UUID) (Task, error) {
	if snap.SnapshotID == nil || snap.DestinationID == nil {
		return Task{}, errors.New("that backup has no snapshot to restore")
	}
	d, err := store.GetBackupDestination(ctx, tx, *snap.DestinationID)
	if err != nil {
		return Task{}, err
	}
	dsec, err := OpenDestSecrets(box, tenantID, d.ID, d.SecretsSealed)
	if err != nil {
		return Task{}, err
	}
	srv, err := store.GetCloudServer(ctx, tx, t.ServerID)
	if err != nil {
		return Task{}, err
	}
	params, err := DestParams(d, dsec, RepoName(t))
	if err != nil {
		return Task{}, err
	}
	deploy, _, err := DeployParams(ctx, tx, box, tenantID, Deploy{Tenant: t, Server: srv})
	if err != nil {
		return Task{}, err
	}
	for k, v := range deploy {
		params[k] = v
	}
	spec, _, err := TenantSpec(ctx, tx, t, false)
	if err != nil {
		return Task{}, err
	}
	params["BACKUP_EXCLUDES"] = strings.Join(spec.BackupExcludes, " ")
	params["SNAPSHOT"] = *snap.SnapshotID
	// Deploy what the restored data was saved with (its manifest).
	params["USE_MANIFEST_IMAGES"] = "1"
	params["HOST_TAG"] = t.ID.String()
	if t.Status == "stopped" {
		params["STOP_AFTER"] = "1"
	}
	task, err := CreateTask(ctx, tx, tenantID, srv, &t.ID, ActionRestore, params, createdBy, 0)
	if err != nil {
		return Task{}, err
	}
	if err := store.SetCloudTenantTask(ctx, tx, t.ID, task.JobID, "restoring"); err != nil {
		return Task{}, err
	}
	_, err = store.InsertCloudBackup(ctx, tx, tenantID, store.CloudBackup{
		CloudTenantID: &t.ID, TenantName: t.Name, PolicyID: t.BackupPolicyID, DestinationID: &d.ID,
		ServerID: &srv.ID, JobID: &task.JobID, Kind: "restore", Trigger: "manual",
		SourceSnapshot: snap.SnapshotID,
	})
	return task, err
}

// StartBackupCheck queues a reachability check of a destination from a
// server.
func StartBackupCheck(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID,
	d store.BackupDestination, srv store.CloudServer, createdBy *uuid.UUID) (Task, error) {
	sec, err := OpenDestSecrets(box, tenantID, d.ID, d.SecretsSealed)
	if err != nil {
		return Task{}, err
	}
	params, err := DestParams(d, sec, CheckRepoName)
	if err != nil {
		return Task{}, err
	}
	return CreateTask(ctx, tx, tenantID, srv, nil, ActionBackupCheck, params, createdBy, 0)
}

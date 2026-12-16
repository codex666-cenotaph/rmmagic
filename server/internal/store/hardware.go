package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// --- collectors ---

// Collector is one enrolled rmmcollector.
type Collector struct {
	ID         uuid.UUID
	SiteID     uuid.UUID
	SiteName   string
	Name       string
	Hostname   string
	MachineID  string
	OS         string
	Arch       string
	Version    string
	BoxPubkey  []byte
	Status     string
	LastSeenAt *time.Time
	LastIP     *string
	CreatedAt  time.Time
	RevokedAt  *time.Time
	// Targets is the number of BMC targets assigned to it.
	Targets int
	// KeyScheme is its identity key's scheme (KeySchemeHybrid, or
	// KeySchemeClassical: must re-enroll); BoxScheme how BMC passwords
	// are sealed to it ("hpke-xwing-sha256-aes256gcm", or the classical
	// "x25519-sealedbox" of collectors enrolled before).
	KeyScheme string
	BoxScheme string
	// TLS of its last request as the TLS front saw it, and as it
	// reported it itself.
	TLSProtocol, TLSCipher, TLSGroup  *string
	TLSSeenAt                         *time.Time
	TLSClientProtocol, TLSClientGroup *string
}

const collectorSelect = `
	SELECT c.id, c.site_id, s.name, c.name, c.hostname, c.machine_id, c.os, c.arch, c.version,
	       c.box_pubkey, c.status, c.last_seen_at, c.last_ip, c.created_at, c.revoked_at,
	       (SELECT count(*) FROM bmc_targets t WHERE t.collector_id = c.id),
	       c.key_scheme, c.box_scheme, c.tls_protocol, c.tls_cipher, c.tls_group, c.tls_seen_at,
	       c.tls_client_protocol, c.tls_client_group
	FROM collectors c JOIN sites s ON s.id = c.site_id`

func scanCollector(row pgx.Row) (Collector, error) {
	var c Collector
	err := row.Scan(&c.ID, &c.SiteID, &c.SiteName, &c.Name, &c.Hostname, &c.MachineID, &c.OS, &c.Arch,
		&c.Version, &c.BoxPubkey, &c.Status, &c.LastSeenAt, &c.LastIP, &c.CreatedAt, &c.RevokedAt, &c.Targets,
		&c.KeyScheme, &c.BoxScheme, &c.TLSProtocol, &c.TLSCipher, &c.TLSGroup, &c.TLSSeenAt,
		&c.TLSClientProtocol, &c.TLSClientGroup)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func ListCollectors(ctx context.Context, tx pgx.Tx) ([]Collector, error) {
	rows, err := tx.Query(ctx, collectorSelect+` ORDER BY c.name, c.created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Collector
	for rows.Next() {
		c, err := scanCollector(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func GetCollector(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Collector, error) {
	return scanCollector(tx.QueryRow(ctx, collectorSelect+` WHERE c.id = $1`, id))
}

// NewCollector is the enrollment input.
type NewCollector struct {
	SiteID    uuid.UUID
	Name      string
	Hostname  string
	MachineID string
	OS        string
	Arch      string
	Version   string
	Pubkey    []byte
	BoxPubkey []byte
	KeyScheme string
	BoxScheme string
	IP        string
}

func CreateCollector(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, in NewCollector) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO collectors (tenant_id, site_id, name, hostname, machine_id, os, arch, version,
		                        pubkey, box_pubkey, last_ip, key_scheme, box_scheme)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id`,
		tenantID, in.SiteID, in.Name, in.Hostname, in.MachineID, in.OS, in.Arch, in.Version,
		in.Pubkey, in.BoxPubkey, in.IP, in.KeyScheme, in.BoxScheme).Scan(&id)
	return id, err
}

func RenameCollector(ctx context.Context, tx pgx.Tx, id uuid.UUID, name string) error {
	return execOne(ctx, tx, `UPDATE collectors SET name = $2 WHERE id = $1`, id, name)
}

// RevokeCollector stops the collector authenticating and unassigns its
// targets, so no BMC credential is handed to it again.
func RevokeCollector(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := execOne(ctx, tx, `
		UPDATE collectors SET status = 'revoked', revoked_at = now()
		WHERE id = $1 AND status = 'active'`, id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE bmc_targets SET collector_id = NULL, updated_at = now() WHERE collector_id = $1`, id)
	return err
}

func DeleteCollector(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	return execOne(ctx, tx, `DELETE FROM collectors WHERE id = $1`, id)
}

// TouchCollector records a request from the collector.
func TouchCollector(ctx context.Context, tx pgx.Tx, id uuid.UUID, ip, version string) error {
	_, err := tx.Exec(ctx, `
		UPDATE collectors SET last_seen_at = now(), last_ip = $2,
		       version = CASE WHEN $3 = '' THEN version ELSE $3 END
		WHERE id = $1`, id, ip, version)
	return err
}

// RecordCollectorTLS stores the TLS facts of a collector's request
// (front facts only when known, as RecordDeviceTLS).
func RecordCollectorTLS(ctx context.Context, tx pgx.Tx, id uuid.UUID, o TLSObservation) error {
	_, err := tx.Exec(ctx, `
		UPDATE collectors SET
		    tls_protocol = COALESCE($2, tls_protocol),
		    tls_cipher   = CASE WHEN $2::text IS NULL THEN tls_cipher ELSE $3 END,
		    tls_group    = CASE WHEN $2::text IS NULL THEN tls_group ELSE $4 END,
		    tls_seen_at  = CASE WHEN $2::text IS NULL THEN tls_seen_at ELSE now() END,
		    tls_client_protocol = COALESCE($5, tls_client_protocol),
		    tls_client_group    = CASE WHEN $5::text IS NULL THEN tls_client_group ELSE $6 END
		WHERE id = $1`, id, nullIfEmpty(o.Protocol), nullIfEmpty(o.Cipher), nullIfEmpty(o.Group),
		nullIfEmpty(o.ClientProtocol), nullIfEmpty(o.ClientGroup))
	return err
}

// AuthCollector is the unscoped lookup used to verify signatures.
type AuthCollector struct {
	TenantID uuid.UUID
	Status   string
	Pubkey   []byte
}

func LookupCollector(ctx context.Context, tx pgx.Tx, id uuid.UUID) (AuthCollector, error) {
	var c AuthCollector
	err := tx.QueryRow(ctx, `SELECT * FROM auth_lookup_collector($1)`, id).Scan(&c.TenantID, &c.Status, &c.Pubkey)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// CloudServerByMachineID returns the name of a cloud server whose
// agent reported this machine id, or "" when there is none. Used to
// keep collectors off cloud servers (and cloud servers off collector
// hosts): a collector holds BMC credentials, a cloud server runs
// customer workloads.
func CloudServerByMachineID(ctx context.Context, tx pgx.Tx, machineID string) (string, error) {
	machineID = strings.TrimSpace(machineID)
	if machineID == "" {
		return "", nil
	}
	var name string
	err := tx.QueryRow(ctx, `
		SELECT cs.name FROM cloud_servers cs
		JOIN inventory_hw hw ON hw.device_id = cs.device_id
		WHERE lower(hw.data->>'machine_id') = lower($1)
		LIMIT 1`, machineID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// CollectorOnDevice returns the name of an active collector running on
// the same machine as the device (by machine id), or "".
func CollectorOnDevice(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (string, error) {
	var name string
	err := tx.QueryRow(ctx, `
		SELECT c.name FROM collectors c
		JOIN inventory_hw hw ON lower(hw.data->>'machine_id') = lower(c.machine_id)
		WHERE hw.device_id = $1 AND c.status = 'active' AND c.machine_id <> ''
		LIMIT 1`, deviceID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// --- BMC targets ---

// BMCTarget is one BMC. PasswordSealed never leaves the server except
// re-sealed to the assigned collector.
type BMCTarget struct {
	ID                  uuid.UUID
	CollectorID         *uuid.UUID
	CollectorName       *string
	Name                string
	Address             string
	Username            string
	PasswordSealed      []byte
	TLSFingerprint      string
	ObservedFingerprint string
	DeviceID            *uuid.UUID
	DeviceHostname      *string
	DevicePinned        bool
	MatchNote           string
	Enabled             bool
	PollIntervalS       int
	CreatedAt           time.Time
	UpdatedAt           time.Time
	Snapshot            *BMCSnapshot
}

// BMCSnapshot is the latest poll of a target.
type BMCSnapshot struct {
	CollectorID  *uuid.UUID
	Status       string
	Error        string
	SerialNumber string
	SystemUUID   string
	Model        string
	Health       string
	PowerState   string
	Data         json.RawMessage
	CollectedAt  time.Time
}

const bmcTargetSelect = `
	SELECT t.id, t.collector_id, c.name, t.name, t.address, t.username, t.password_sealed,
	       t.tls_fingerprint, t.observed_fingerprint, t.device_id, d.hostname, t.device_pinned,
	       t.match_note, t.enabled, t.poll_interval_s, t.created_at, t.updated_at,
	       s.collector_id, s.status, s.error, s.serial_number, s.system_uuid, s.model,
	       s.health, s.power_state, s.collected_at
	FROM bmc_targets t
	LEFT JOIN collectors c ON c.id = t.collector_id
	LEFT JOIN devices d ON d.id = t.device_id
	LEFT JOIN bmc_snapshots s ON s.target_id = t.id`

func scanBMCTarget(row pgx.Row) (BMCTarget, error) {
	var t BMCTarget
	var (
		sColl                                 *uuid.UUID
		sStatus, sErr, sSerial, sUUID, sModel *string
		sHealth, sPower                       *string
		sAt                                   *time.Time
	)
	err := row.Scan(&t.ID, &t.CollectorID, &t.CollectorName, &t.Name, &t.Address, &t.Username, &t.PasswordSealed,
		&t.TLSFingerprint, &t.ObservedFingerprint, &t.DeviceID, &t.DeviceHostname, &t.DevicePinned,
		&t.MatchNote, &t.Enabled, &t.PollIntervalS, &t.CreatedAt, &t.UpdatedAt,
		&sColl, &sStatus, &sErr, &sSerial, &sUUID, &sModel, &sHealth, &sPower, &sAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	if sStatus != nil && sAt != nil {
		t.Snapshot = &BMCSnapshot{
			CollectorID: sColl, Status: *sStatus, Error: deref(sErr), SerialNumber: deref(sSerial),
			SystemUUID: deref(sUUID), Model: deref(sModel), Health: deref(sHealth),
			PowerState: deref(sPower), CollectedAt: *sAt,
		}
	}
	return t, nil
}

func listBMCTargets(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]BMCTarget, error) {
	rows, err := tx.Query(ctx, bmcTargetSelect+" "+where+` ORDER BY t.name, t.created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BMCTarget
	for rows.Next() {
		t, err := scanBMCTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func ListBMCTargets(ctx context.Context, tx pgx.Tx) ([]BMCTarget, error) {
	return listBMCTargets(ctx, tx, "")
}

// ListCollectorTargets returns the enabled targets assigned to a collector.
func ListCollectorTargets(ctx context.Context, tx pgx.Tx, collectorID uuid.UUID) ([]BMCTarget, error) {
	return listBMCTargets(ctx, tx, `WHERE t.collector_id = $1 AND t.enabled`, collectorID)
}

func GetBMCTarget(ctx context.Context, tx pgx.Tx, id uuid.UUID) (BMCTarget, error) {
	return scanBMCTarget(tx.QueryRow(ctx, bmcTargetSelect+` WHERE t.id = $1`, id))
}

// GetDeviceBMCTarget returns the target linked to a device.
func GetDeviceBMCTarget(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (BMCTarget, error) {
	return scanBMCTarget(tx.QueryRow(ctx, bmcTargetSelect+` WHERE t.device_id = $1`, deviceID))
}

// BMCTargetInput is the writable part of a target.
type BMCTargetInput struct {
	CollectorID    *uuid.UUID
	Name           string
	Address        string
	Username       string
	PasswordSealed []byte // nil on update: keep
	TLSFingerprint string
	DeviceID       *uuid.UUID
	DevicePinned   bool
	Enabled        bool
	PollIntervalS  int
}

// CreateBMCTargetWithID inserts a target under a caller-chosen id (the
// sealed password is bound to it).
func CreateBMCTargetWithID(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID, in BMCTargetInput, createdBy *uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO bmc_targets (id, tenant_id, collector_id, name, address, username, password_sealed,
		                         tls_fingerprint, device_id, device_pinned, enabled, poll_interval_s, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		id, tenantID, in.CollectorID, in.Name, in.Address, in.Username, in.PasswordSealed,
		in.TLSFingerprint, in.DeviceID, in.DevicePinned, in.Enabled, in.PollIntervalS, createdBy)
	return mapUniqueViolation(err)
}

// UpdateBMCTarget writes the target. A changed address drops the
// observed fingerprint and the snapshot (they belong to the old BMC).
func UpdateBMCTarget(ctx context.Context, tx pgx.Tx, id uuid.UUID, in BMCTargetInput) error {
	var oldAddress string
	if err := tx.QueryRow(ctx, `SELECT address FROM bmc_targets WHERE id = $1 FOR UPDATE`, id).Scan(&oldAddress); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	_, err := tx.Exec(ctx, `
		UPDATE bmc_targets SET collector_id = $2, name = $3, address = $4, username = $5,
		       password_sealed = coalesce($6, password_sealed), tls_fingerprint = $7,
		       device_id = $8, device_pinned = $9, enabled = $10, poll_interval_s = $11,
		       match_note = CASE WHEN $9 THEN '' ELSE match_note END,
		       observed_fingerprint = CASE WHEN address = $4 THEN observed_fingerprint ELSE '' END,
		       updated_at = now()
		WHERE id = $1`,
		id, in.CollectorID, in.Name, in.Address, in.Username, in.PasswordSealed, in.TLSFingerprint,
		in.DeviceID, in.DevicePinned, in.Enabled, in.PollIntervalS)
	if err != nil {
		return mapUniqueViolation(err)
	}
	if oldAddress != in.Address {
		_, err = tx.Exec(ctx, `DELETE FROM bmc_snapshots WHERE target_id = $1`, id)
	}
	return err
}

func DeleteBMCTarget(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	return execOne(ctx, tx, `DELETE FROM bmc_targets WHERE id = $1`, id)
}

// PinBMCFingerprint pins the certificate the collector observed. The
// caller passes the fingerprint it showed the administrator, so a
// certificate that changed in between is never pinned unseen.
func PinBMCFingerprint(ctx context.Context, tx pgx.Tx, id uuid.UUID, fingerprint string) error {
	tag, err := tx.Exec(ctx, `
		UPDATE bmc_targets SET tls_fingerprint = observed_fingerprint, updated_at = now()
		WHERE id = $1 AND observed_fingerprint <> '' AND observed_fingerprint = $2`, id, fingerprint)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}

// RecordBMCSnapshot stores the latest poll and the observed certificate.
func RecordBMCSnapshot(ctx context.Context, tx pgx.Tx, tenantID, targetID, collectorID uuid.UUID,
	observedFP string, s BMCSnapshot) error {
	if observedFP != "" {
		if _, err := tx.Exec(ctx, `
			UPDATE bmc_targets SET observed_fingerprint = $2 WHERE id = $1 AND observed_fingerprint <> $2`,
			targetID, observedFP); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO bmc_snapshots (target_id, tenant_id, collector_id, status, error, serial_number,
		                           system_uuid, model, health, power_state, data, collected_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, now())
		ON CONFLICT (target_id) DO UPDATE SET
		    collector_id = EXCLUDED.collector_id, status = EXCLUDED.status, error = EXCLUDED.error,
		    serial_number = CASE WHEN EXCLUDED.status = 'ok' THEN EXCLUDED.serial_number ELSE bmc_snapshots.serial_number END,
		    system_uuid = CASE WHEN EXCLUDED.status = 'ok' THEN EXCLUDED.system_uuid ELSE bmc_snapshots.system_uuid END,
		    model = CASE WHEN EXCLUDED.status = 'ok' THEN EXCLUDED.model ELSE bmc_snapshots.model END,
		    health = EXCLUDED.health, power_state = EXCLUDED.power_state,
		    data = CASE WHEN EXCLUDED.status = 'ok' THEN EXCLUDED.data ELSE bmc_snapshots.data END,
		    collected_at = EXCLUDED.collected_at, updated_at = now()
		WHERE bmc_snapshots.collected_at <= EXCLUDED.collected_at`,
		targetID, tenantID, collectorID, s.Status, s.Error, s.SerialNumber, s.SystemUUID, s.Model,
		s.Health, s.PowerState, s.Data, s.CollectedAt)
	return err
}

// GetBMCSnapshotData returns the full snapshot document of a target.
func GetBMCSnapshotData(ctx context.Context, tx pgx.Tx, targetID uuid.UUID) (json.RawMessage, error) {
	var data json.RawMessage
	err := tx.QueryRow(ctx, `SELECT data FROM bmc_snapshots WHERE target_id = $1`, targetID).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return data, err
}

// junkSerials are placeholder values firmware ships instead of a real
// serial number; matching on them would link unrelated machines.
var junkSerials = map[string]bool{
	"": true, "0": true, "none": true, "n/a": true, "na": true, "unknown": true,
	"not specified": true, "not available": true, "default string": true,
	"to be filled by o.e.m.": true, "system serial number": true, "0123456789": true,
	"chassis serial number": true, "00000000": true,
}

// NormalizeSerial trims and lowercases a serial number, returning ""
// for placeholders.
func NormalizeSerial(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if junkSerials[s] || strings.Trim(s, "0") == "" {
		return ""
	}
	return s
}

// NormalizeSystemUUID lowercases an SMBIOS UUID, returning "" for the
// all-zero / all-F placeholders.
func NormalizeSystemUUID(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	bare := strings.ReplaceAll(s, "-", "")
	if len(bare) != 32 || strings.Trim(bare, "0") == "" || strings.Trim(bare, "f") == "" {
		return ""
	}
	return s
}

// MatchBMCDevice links an unpinned target to the agent device that
// reported the same serial number or SMBIOS UUID. The result note is
// stored for the UI: "", "no device reports serial …", or an ambiguity.
func MatchBMCDevice(ctx context.Context, tx pgx.Tx, targetID uuid.UUID, serial, systemUUID string) error {
	serial, systemUUID = NormalizeSerial(serial), NormalizeSystemUUID(systemUUID)
	var pinned bool
	var current *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT device_pinned, device_id FROM bmc_targets WHERE id = $1`, targetID).
		Scan(&pinned, &current); err != nil {
		return err
	}
	if pinned {
		return nil
	}
	if serial == "" && systemUUID == "" {
		_, err := tx.Exec(ctx, `UPDATE bmc_targets SET match_note = $2 WHERE id = $1`,
			targetID, "the BMC reports no serial number or UUID")
		return err
	}
	rows, err := tx.Query(ctx, `
		SELECT d.id FROM devices d JOIN inventory_hw hw ON hw.device_id = d.id
		WHERE d.status = 'active' AND (
		      ($1 <> '' AND lower(trim(hw.data->>'system_serial')) = $1)
		   OR ($2 <> '' AND lower(trim(hw.data->>'system_uuid')) = $2))`, serial, systemUUID)
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var device *uuid.UUID
	note := ""
	switch len(ids) {
	case 0:
		note = "no device reports serial number " + serial
		if serial == "" {
			note = "no device reports system UUID " + systemUUID
		}
	case 1:
		device = &ids[0]
	default:
		note = "several devices report this serial number; link the device by hand"
	}
	if device != nil {
		// Another target may already hold the device (unique index).
		var other uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM bmc_targets WHERE device_id = $1 AND id <> $2`, *device, targetID).Scan(&other)
		if err == nil {
			device, note = nil, "the matching device is already linked to another BMC"
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if device == nil && current == nil && note == "" {
		return nil
	}
	_, err = tx.Exec(ctx, `UPDATE bmc_targets SET device_id = $2, match_note = $3 WHERE id = $1`, targetID, device, note)
	return err
}

// EvalHardware is one device's BMC snapshot as the evaluator sees it.
type EvalHardware struct {
	TargetName    string
	Status        string
	Error         string
	Data          json.RawMessage
	CollectedAt   time.Time
	PollIntervalS int
}

func loadEvalHardware(ctx context.Context, tx pgx.Tx, out []EvalDevice, idx map[uuid.UUID]int) error {
	rows, err := tx.Query(ctx, `
		SELECT t.device_id, t.name, t.poll_interval_s, s.status, s.error, s.data, s.collected_at
		FROM bmc_targets t JOIN bmc_snapshots s ON s.target_id = t.id
		WHERE t.device_id IS NOT NULL AND t.enabled`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var deviceID uuid.UUID
		var h EvalHardware
		if err := rows.Scan(&deviceID, &h.TargetName, &h.PollIntervalS, &h.Status, &h.Error, &h.Data, &h.CollectedAt); err != nil {
			return err
		}
		if i, ok := idx[deviceID]; ok {
			out[i].Hardware = &h
		}
	}
	return rows.Err()
}

// ErrConflict: the request conflicts with the current state (a changed
// certificate, a device already linked to another BMC).
var ErrConflict = errors.New("conflict")

func mapUniqueViolation(err error) error {
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// execOne runs a statement that must affect exactly one row.
func execOne(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Alert is serialized directly to API clients; the JSON tags must match the
// snake_case shape the dashboard expects (docs/API.md). Without them the
// default PascalCase field names ship and the Alerts page reads undefined
// fields — the same class of crash the Policies page hit.
//
// RuleType is "pack" for monitoring pack rules (PackID/RuleID set) or
// "cloud_vip" for the cluster floating IP monitor. PackName and RuleName
// are not stored: the API fills them from the tenant's pack registry.
type Alert struct {
	ID           uuid.UUID       `json:"id"`
	DeviceID     uuid.UUID       `json:"device_id"`
	Hostname     string          `json:"hostname"`
	SiteID       uuid.UUID       `json:"site_id"`
	CustomerID   uuid.UUID       `json:"customer_id"`
	AssignmentID *uuid.UUID      `json:"assignment_id"`
	RuleType     string          `json:"rule_type"`
	PackID       *string         `json:"pack_id"`
	RuleID       *string         `json:"rule_id"`
	Instance     string          `json:"instance"`
	PackName     *string         `json:"pack_name"`
	RuleName     *string         `json:"rule_name"`
	DedupKey     string          `json:"dedup_key"`
	Severity     string          `json:"severity"`
	Message      string          `json:"message"`
	Details      json.RawMessage `json:"details"`
	ChannelIDs   []uuid.UUID     `json:"channel_ids"`
	Status       string          `json:"status"`
	FiredAt      time.Time       `json:"fired_at"`
	ResolvedAt   *time.Time      `json:"resolved_at"`
	AckedBy      *uuid.UUID      `json:"acked_by"`
	AckedAt      *time.Time      `json:"acked_at"`
}

const alertSelect = `
	SELECT a.id, a.device_id, d.hostname, d.site_id, s.customer_id,
	       a.assignment_id, a.rule_type, a.pack_id, a.rule_id, a.instance, a.dedup_key, a.severity, a.message, a.details,
	       a.channel_ids, a.status, a.fired_at, a.resolved_at, a.acked_by, a.acked_at
	FROM alerts a
	JOIN devices d ON d.id = a.device_id
	JOIN sites s ON s.id = d.site_id`

func scanAlert(row pgx.Row) (Alert, error) {
	var a Alert
	err := row.Scan(&a.ID, &a.DeviceID, &a.Hostname, &a.SiteID, &a.CustomerID,
		&a.AssignmentID, &a.RuleType, &a.PackID, &a.RuleID, &a.Instance, &a.DedupKey, &a.Severity, &a.Message, &a.Details,
		&a.ChannelIDs, &a.Status, &a.FiredAt, &a.ResolvedAt, &a.AckedBy, &a.AckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// AlertScope restricts ListAlerts to alerts on devices in the given
// customers or sites. A nil *AlertScope means no restriction (tenant-wide
// caller); a non-nil scope with both lists empty matches nothing.
type AlertScope struct {
	CustomerIDs []uuid.UUID
	SiteIDs     []uuid.UUID
}

// ListAlerts returns alerts newest first. status filters to
// firing/resolved; empty means both. deviceID nil means all devices.
// scope, when non-nil, is applied in SQL before LIMIT so scoped callers
// still get up to limit visible rows.
func ListAlerts(ctx context.Context, tx pgx.Tx, status string, deviceID *uuid.UUID, scope *AlertScope, limit int) ([]Alert, error) {
	q := alertSelect
	var args []any
	var conds []string
	if scope != nil {
		customers, sites := scope.CustomerIDs, scope.SiteIDs
		if customers == nil {
			customers = []uuid.UUID{}
		}
		if sites == nil {
			sites = []uuid.UUID{}
		}
		args = append(args, customers, sites)
		conds = append(conds, fmt.Sprintf("(s.customer_id = ANY($%d) OR d.site_id = ANY($%d))", len(args)-1, len(args)))
	}
	if status != "" {
		args = append(args, status)
		conds = append(conds, fmt.Sprintf("a.status = $%d", len(args)))
	}
	if deviceID != nil {
		args = append(args, *deviceID)
		conds = append(conds, fmt.Sprintf("a.device_id = $%d", len(args)))
	}
	for i, c := range conds {
		if i == 0 {
			q += " WHERE " + c
		} else {
			q += " AND " + c
		}
	}
	args = append(args, limit)
	q += fmt.Sprintf(" ORDER BY a.fired_at DESC LIMIT $%d", len(args))

	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func GetAlert(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Alert, error) {
	return scanAlert(tx.QueryRow(ctx, alertSelect+" WHERE a.id = $1", id))
}

// Alert rule types: monitoring pack rules, and the cluster floating IP
// monitor (a system alert outside packs).
const (
	RuleTypePack     = "pack"
	RuleTypeCloudVIP = "cloud_vip"
)

// FiringAlert is the minimal view the evaluator needs of an open alert.
// PackID and RuleID are empty for alerts outside packs (cloud_vip).
type FiringAlert struct {
	ID         uuid.UUID
	RuleType   string
	PackID     string
	RuleID     string
	DedupKey   string
	Severity   string
	ChannelIDs []uuid.UUID
}

const firingSelect = `
	SELECT id, rule_type, coalesce(pack_id, ''), coalesce(rule_id, ''), dedup_key, severity, channel_ids
	FROM alerts`

func scanFiring(rows pgx.Rows) ([]FiringAlert, error) {
	defer rows.Close()
	var out []FiringAlert
	for rows.Next() {
		var a FiringAlert
		if err := rows.Scan(&a.ID, &a.RuleType, &a.PackID, &a.RuleID, &a.DedupKey, &a.Severity, &a.ChannelIDs); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func ListFiringAlertsForDevice(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) ([]FiringAlert, error) {
	rows, err := tx.Query(ctx, firingSelect+` WHERE device_id = $1 AND status = 'firing'`, deviceID)
	if err != nil {
		return nil, err
	}
	return scanFiring(rows)
}

// ListFiringAlerts returns every firing alert of the tenant by device, for
// one evaluation pass.
func ListFiringAlerts(ctx context.Context, tx pgx.Tx) (map[uuid.UUID][]FiringAlert, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, id, rule_type, coalesce(pack_id, ''), coalesce(rule_id, ''), dedup_key, severity, channel_ids
		FROM alerts WHERE status = 'firing'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID][]FiringAlert{}
	for rows.Next() {
		var dev uuid.UUID
		var a FiringAlert
		if err := rows.Scan(&dev, &a.ID, &a.RuleType, &a.PackID, &a.RuleID, &a.DedupKey, &a.Severity, &a.ChannelIDs); err != nil {
			return nil, err
		}
		out[dev] = append(out[dev], a)
	}
	return out, rows.Err()
}

// NewAlert is an alert to open. Pack rule alerts set RuleType
// RuleTypePack with PackID/RuleID (Instance is the health tree instance,
// "" for pack-level conditions) and the attributed assignment; system
// alerts (cloud_vip) leave those empty.
type NewAlert struct {
	RuleType     string
	PackID       string
	RuleID       string
	Instance     string
	AssignmentID *uuid.UUID
	DedupKey     string
	Severity     string
	Message      string
	Details      json.RawMessage
	ChannelIDs   []uuid.UUID
}

func nullStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// OpenAlert inserts a firing alert unless one is already open for the
// dedup key (the partial unique index makes this race-safe across
// workers). Returns the new alert ID and true when a row was inserted.
func OpenAlert(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, a NewAlert) (uuid.UUID, bool, error) {
	details := a.Details
	if details == nil {
		details = json.RawMessage(`{}`)
	}
	channelIDs := a.ChannelIDs
	if channelIDs == nil {
		channelIDs = []uuid.UUID{}
	}
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO alerts (tenant_id, device_id, rule_type, pack_id, rule_id, instance, assignment_id,
		                    dedup_key, severity, message, details, channel_ids)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (tenant_id, dedup_key) WHERE status = 'firing' DO NOTHING
		RETURNING id`,
		tenantID, deviceID, a.RuleType, nullStr(a.PackID), nullStr(a.RuleID), a.Instance, a.AssignmentID,
		a.DedupKey, a.Severity, a.Message, details, channelIDs).
		Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil // already firing
	}
	return id, err == nil, err
}

// UpdateAlertSeverity changes the severity of a firing alert in place
// (a threshold rule moved between warning and critical under the same
// dedup key), with the message and details of the new level. Returns
// ErrNotFound when the alert is no longer firing.
func UpdateAlertSeverity(ctx context.Context, tx pgx.Tx, id uuid.UUID, severity, message string, details json.RawMessage) error {
	if details == nil {
		details = json.RawMessage(`{}`)
	}
	tag, err := tx.Exec(ctx, `
		UPDATE alerts SET severity = $2, message = $3, details = $4
		WHERE id = $1 AND status = 'firing'`, id, severity, message, details)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ResolveAlert closes one firing alert; returns ErrNotFound when it was
// not firing (already resolved or unknown).
func ResolveAlert(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	tag, err := tx.Exec(ctx, `
		UPDATE alerts SET status = 'resolved', resolved_at = now()
		WHERE id = $1 AND status = 'firing'`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func AckAlert(ctx context.Context, tx pgx.Tx, id, userID uuid.UUID) error {
	tag, err := tx.Exec(ctx, `
		UPDATE alerts SET acked_by = $2, acked_at = now()
		WHERE id = $1 AND status = 'firing' AND acked_at IS NULL`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ResolveAlertsForDecommissioned closes open alerts on devices that are
// no longer active; their conditions can never be re-confirmed.
func ResolveAlertsForDecommissioned(ctx context.Context, tx pgx.Tx) (int64, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE alerts SET status = 'resolved', resolved_at = now()
		WHERE status = 'firing'
		  AND device_id IN (SELECT id FROM devices WHERE status <> 'active')`)
	return tag.RowsAffected(), err
}

// --- evaluation inputs ---

// EvalDevice is one active device plus the telemetry the evaluator
// needs, assembled by CollectEvalDevices.
type EvalDevice struct {
	DeviceID   uuid.UUID
	SiteID     uuid.UUID
	CustomerID uuid.UUID
	Tags       []string // effective tags
	ManualTags []string
	Hostname   string
	OS         string // devices.os: linux, windows, darwin
	LastSeenAt *time.Time

	HasRecentStats bool
	StatsAt        *time.Time // newest stats sample in the window
	AvgCPUPct      float64
	MemUsedPct     float64
	Disks          json.RawMessage // latest sample's [{mount, used, total}]

	Services          json.RawMessage // latest [{name, state}]
	ServicesUpdatedAt *time.Time

	// Software discovery: when the last pass ran, which rules it
	// evaluated, what it found installed, and the latest monitor
	// snapshots (keyed by monitor name).
	DiscoveryRanAt    *time.Time
	DiscoveryRules    []string
	InstalledSoftware []string
	Monitors          map[string]MonitorSnapshot

	// Hardware is the latest BMC snapshot of the target linked to the
	// device (out-of-band monitoring), nil when there is none.
	Hardware *EvalHardware

	// Facts from inventory and the last OS update scan, for automatic
	// tags (os_name, chassis, device_role probes).
	Facts EvalFacts
}

// EvalFacts are a device's inventory facts (see packs.DeviceFacts).
type EvalFacts struct {
	Platform, PlatformVersion string
	ProductType, ChassisType  string
	Virtualization            string
	SystemModel               string
	Graphical                 *bool
	OSStatusName              string // device_os_status.os_name
	DetectedClass             string // device_os_status.detected_class
}

// CollectEvalDevices loads all active devices with recent stats
// aggregates (window for CPU averaging) and latest service states, in
// a few set-based queries instead of per-device round trips.
func CollectEvalDevices(ctx context.Context, tx pgx.Tx, window time.Duration) ([]EvalDevice, error) {
	return collectEvalDevices(ctx, tx, window, nil)
}

// CollectEvalDevice loads one active device like CollectEvalDevices
// (ErrNotFound when it is not active).
func CollectEvalDevice(ctx context.Context, tx pgx.Tx, window time.Duration, id uuid.UUID) (EvalDevice, error) {
	out, err := collectEvalDevices(ctx, tx, window, &id)
	if err != nil {
		return EvalDevice{}, err
	}
	if len(out) == 0 {
		return EvalDevice{}, ErrNotFound
	}
	return out[0], nil
}

func collectEvalDevices(ctx context.Context, tx pgx.Tx, window time.Duration, only *uuid.UUID) ([]EvalDevice, error) {
	rows, err := tx.Query(ctx, `
		SELECT d.id, d.site_id, s.customer_id, d.tags, d.manual_tags, d.hostname, d.os, d.last_seen_at
		FROM devices d JOIN sites s ON s.id = d.site_id
		WHERE d.status = 'active' AND ($1::uuid IS NULL OR d.id = $1)`, only)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EvalDevice
	idx := map[uuid.UUID]int{}
	for rows.Next() {
		var d EvalDevice
		if err := rows.Scan(&d.DeviceID, &d.SiteID, &d.CustomerID, &d.Tags, &d.ManualTags, &d.Hostname, &d.OS, &d.LastSeenAt); err != nil {
			return nil, err
		}
		idx[d.DeviceID] = len(out)
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	since := time.Now().Add(-window)
	srows, err := tx.Query(ctx, `
		SELECT device_id, avg(cpu_pct), max(ts),
		       (array_agg(mem_used ORDER BY ts DESC))[1],
		       (array_agg(mem_total ORDER BY ts DESC))[1],
		       (array_agg(disks ORDER BY ts DESC))[1]
		FROM device_stats WHERE ts >= $1 AND ($2::uuid IS NULL OR device_id = $2) GROUP BY device_id`, since, only)
	if err != nil {
		return nil, err
	}
	defer srows.Close()
	for srows.Next() {
		var deviceID uuid.UUID
		var avgCPU float64
		var statsAt time.Time
		var memUsed, memTotal int64
		var disks json.RawMessage
		if err := srows.Scan(&deviceID, &avgCPU, &statsAt, &memUsed, &memTotal, &disks); err != nil {
			return nil, err
		}
		if i, ok := idx[deviceID]; ok {
			out[i].HasRecentStats = true
			out[i].StatsAt = &statsAt
			out[i].AvgCPUPct = avgCPU
			if memTotal > 0 {
				out[i].MemUsedPct = float64(memUsed) / float64(memTotal) * 100
			}
			out[i].Disks = disks
		}
	}
	if err := srows.Err(); err != nil {
		return nil, err
	}

	svcRows, err := tx.Query(ctx, `SELECT device_id, services, updated_at FROM device_services
		WHERE $1::uuid IS NULL OR device_id = $1`, only)
	if err != nil {
		return nil, err
	}
	defer svcRows.Close()
	for svcRows.Next() {
		var deviceID uuid.UUID
		var services json.RawMessage
		var updatedAt time.Time
		if err := svcRows.Scan(&deviceID, &services, &updatedAt); err != nil {
			return nil, err
		}
		if i, ok := idx[deviceID]; ok {
			out[i].Services = services
			out[i].ServicesUpdatedAt = &updatedAt
		}
	}
	if err := svcRows.Err(); err != nil {
		return nil, err
	}
	svcRows.Close()

	if err := loadEvalDiscovery(ctx, tx, out, idx); err != nil {
		return nil, err
	}
	if err := loadEvalHardware(ctx, tx, out, idx); err != nil {
		return nil, err
	}
	if err := loadEvalFacts(ctx, tx, out, idx, only); err != nil {
		return nil, err
	}
	return out, nil
}

// loadEvalFacts reads the role facts from inventory and the OS update
// status.
func loadEvalFacts(ctx context.Context, tx pgx.Tx, out []EvalDevice, idx map[uuid.UUID]int, only *uuid.UUID) error {
	rows, err := tx.Query(ctx, `
		SELECT d.id, coalesce(h.data->>'platform', ''), coalesce(h.data->>'platform_version', ''),
		       coalesce(h.data->>'product_type', ''), coalesce(h.data->>'chassis_type', ''),
		       coalesce(h.data->>'virtualization', ''), coalesce(h.data->>'system_model', ''),
		       CASE jsonb_typeof(h.data->'graphical') WHEN 'boolean' THEN (h.data->>'graphical')::boolean END,
		       coalesce(o.os_name, ''), coalesce(o.detected_class, '')
		FROM devices d
		LEFT JOIN inventory_hw h ON h.device_id = d.id
		LEFT JOIN device_os_status o ON o.device_id = d.id
		WHERE d.status = 'active' AND ($1::uuid IS NULL OR d.id = $1)
		  AND (h.device_id IS NOT NULL OR o.device_id IS NOT NULL)`, only)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var f EvalFacts
		if err := rows.Scan(&id, &f.Platform, &f.PlatformVersion, &f.ProductType, &f.ChassisType, &f.Virtualization,
			&f.SystemModel, &f.Graphical, &f.OSStatusName, &f.DetectedClass); err != nil {
			return err
		}
		if i, ok := idx[id]; ok {
			out[i].Facts = f
		}
	}
	return rows.Err()
}

// --- notification outbox ---

// EnqueueDeliveries inserts one pending delivery per channel that still
// exists (stale channel IDs on assignments/alerts are skipped). event is
// fired, resolved or severity_changed.
func EnqueueDeliveries(ctx context.Context, tx pgx.Tx, tenantID, alertID uuid.UUID, channelIDs []uuid.UUID, event string) error {
	if len(channelIDs) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO notification_deliveries (tenant_id, alert_id, channel_id, event)
		SELECT $1, $2, c.id, $4
		FROM notification_channels c WHERE c.id = ANY($3)`,
		tenantID, alertID, channelIDs, event)
	return err
}

// Delivery is one claimed outbox row joined with everything the sender
// needs.
type Delivery struct {
	ID        uuid.UUID
	AlertID   uuid.UUID
	ChannelID uuid.UUID
	Event     string
	Attempts  int
}

const maxDeliveryAttempts = 5

// ClaimDueDeliveries claims up to limit due pending deliveries with
// SKIP LOCKED and pre-schedules the next retry (exponential backoff),
// so a crashed worker never loses or duplicates a notification beyond
// at-least-once semantics. The actual send happens after commit.
func ClaimDueDeliveries(ctx context.Context, tx pgx.Tx, limit int) ([]Delivery, error) {
	rows, err := tx.Query(ctx, `
		UPDATE notification_deliveries nd
		SET attempts = nd.attempts + 1,
		    next_attempt_at = now() + least(power(2, nd.attempts)::int, 60) * interval '1 minute'
		WHERE nd.id IN (
			SELECT id FROM notification_deliveries
			WHERE status = 'pending' AND next_attempt_at <= now()
			ORDER BY created_at
			FOR UPDATE SKIP LOCKED
			LIMIT $1
		)
		RETURNING nd.id, nd.alert_id, nd.channel_id, nd.event, nd.attempts`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		var d Delivery
		if err := rows.Scan(&d.ID, &d.AlertID, &d.ChannelID, &d.Event, &d.Attempts); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func MarkDeliverySent(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		UPDATE notification_deliveries SET status = 'sent', sent_at = now(), last_error = NULL
		WHERE id = $1`, id)
	return err
}

// MarkDeliveryError records a failed attempt; after the attempt budget
// is spent the delivery moves to failed and stops retrying.
func MarkDeliveryError(ctx context.Context, tx pgx.Tx, id uuid.UUID, attempt int, sendErr string) error {
	if len(sendErr) > 500 {
		sendErr = sendErr[:500]
	}
	status := "pending"
	if attempt >= maxDeliveryAttempts {
		status = "failed"
	}
	_, err := tx.Exec(ctx, `
		UPDATE notification_deliveries SET status = $2, last_error = $3 WHERE id = $1`,
		id, status, sendErr)
	return err
}

// ListFiringAlertsByRule lists the firing alerts of one rule type.
func ListFiringAlertsByRule(ctx context.Context, tx pgx.Tx, ruleType string) ([]FiringAlert, error) {
	rows, err := tx.Query(ctx, firingSelect+` WHERE rule_type = $1 AND status = 'firing'`, ruleType)
	if err != nil {
		return nil, err
	}
	return scanFiring(rows)
}

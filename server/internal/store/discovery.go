package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DetectedSoftware is one piece of software an agent's discovery rules
// found installed on a device (wire shape of the agent report).
type DetectedSoftware struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name"`
	Category    string   `json:"category"`
	Installed   bool     `json:"installed"`
	Active      bool     `json:"active"`
	Version     string   `json:"version,omitempty"`
	Variants    []string `json:"variants,omitempty"`
	Evidence    []string `json:"evidence,omitempty"`
	Monitor     string   `json:"monitor,omitempty"`
}

// DeviceSoftware is a stored detection plus its first/last seen times.
type DeviceSoftware struct {
	DetectedSoftware
	DeviceID    uuid.UUID `json:"device_id"`
	FirstSeenAt time.Time `json:"first_seen_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// ApplyDiscovery replaces the device's discovery state with a report:
// detections are upserted (first_seen_at preserved), and software for
// rules the agent evaluated but did not report is removed together with
// its monitor snapshot — the software was uninstalled.
func ApplyDiscovery(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID,
	ranAt time.Time, rules []string, found []DetectedSoftware) error {
	if rules == nil {
		rules = []string{}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO device_discovery (device_id, tenant_id, ran_at, rules)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (device_id) DO UPDATE
		SET ran_at = EXCLUDED.ran_at, rules = EXCLUDED.rules, updated_at = now()`,
		deviceID, tenantID, ranAt, rules); err != nil {
		return err
	}

	keep := make([]string, 0, len(found))
	for _, d := range found {
		keep = append(keep, d.Name)
		variants, evidence := d.Variants, d.Evidence
		if variants == nil {
			variants = []string{}
		}
		if evidence == nil {
			evidence = []string{}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO device_software (tenant_id, device_id, name, display_name, category,
			                             active, version, variants, evidence, monitor)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (device_id, name) DO UPDATE
			SET display_name = EXCLUDED.display_name, category = EXCLUDED.category,
			    active = EXCLUDED.active, version = EXCLUDED.version,
			    variants = EXCLUDED.variants, evidence = EXCLUDED.evidence,
			    monitor = EXCLUDED.monitor, updated_at = now()`,
			tenantID, deviceID, d.Name, d.DisplayName, d.Category,
			d.Active, d.Version, variants, evidence, d.Monitor); err != nil {
			return err
		}
	}

	// Only rules this agent evaluated are authoritative; software from a
	// rule it doesn't know (older agent, removed local rule) is kept.
	if _, err := tx.Exec(ctx, `
		DELETE FROM device_software
		WHERE device_id = $1 AND name = ANY($2) AND NOT (name = ANY($3))`,
		deviceID, rules, keep); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		DELETE FROM device_monitors
		WHERE device_id = $1 AND name = ANY($2) AND NOT (name = ANY($3))`,
		deviceID, rules, keep)
	return err
}

// MonitorSnapshot is the latest output of one monitor on one device.
type MonitorSnapshot struct {
	Status      string          `json:"status"`
	Error       string          `json:"error,omitempty"`
	Data        json.RawMessage `json:"data"`
	CollectedAt time.Time       `json:"collected_at"`
}

// UpsertMonitors stores the latest snapshot per monitor.
func UpsertMonitors(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID,
	collectedAt time.Time, snaps map[string]MonitorSnapshot) error {
	for name, s := range snaps {
		data := s.Data
		if len(data) == 0 {
			data = json.RawMessage("null")
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO device_monitors (tenant_id, device_id, name, status, error, data, collected_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (device_id, name) DO UPDATE
			SET status = EXCLUDED.status, error = EXCLUDED.error, data = EXCLUDED.data,
			    collected_at = EXCLUDED.collected_at, updated_at = now()`,
			tenantID, deviceID, name, s.Status, s.Error, data, collectedAt); err != nil {
			return err
		}
	}
	return nil
}

// DeviceDiscovery is the per-device dashboard view.
type DeviceDiscovery struct {
	RanAt    *time.Time
	Rules    []string
	Software []DeviceSoftware
	Monitors map[string]MonitorSnapshot
}

const softwareCols = `device_id, name, display_name, category, active, version,
	variants, evidence, monitor, first_seen_at, updated_at`

func scanSoftware(row pgx.Row) (DeviceSoftware, error) {
	var s DeviceSoftware
	err := row.Scan(&s.DeviceID, &s.Name, &s.DisplayName, &s.Category, &s.Active, &s.Version,
		&s.Variants, &s.Evidence, &s.Monitor, &s.FirstSeenAt, &s.UpdatedAt)
	s.Installed = true
	return s, err
}

func GetDeviceDiscovery(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (DeviceDiscovery, error) {
	out := DeviceDiscovery{Rules: []string{}, Software: []DeviceSoftware{}, Monitors: map[string]MonitorSnapshot{}}
	err := tx.QueryRow(ctx, `SELECT ran_at, rules FROM device_discovery WHERE device_id = $1`, deviceID).
		Scan(&out.RanAt, &out.Rules)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}

	rows, err := tx.Query(ctx, `SELECT `+softwareCols+` FROM device_software
		WHERE device_id = $1 ORDER BY name`, deviceID)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		s, err := scanSoftware(rows)
		if err != nil {
			rows.Close()
			return out, err
		}
		out.Software = append(out.Software, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}

	mrows, err := tx.Query(ctx, `SELECT name, status, error, data, collected_at
		FROM device_monitors WHERE device_id = $1`, deviceID)
	if err != nil {
		return out, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var name string
		var m MonitorSnapshot
		if err := mrows.Scan(&name, &m.Status, &m.Error, &m.Data, &m.CollectedAt); err != nil {
			return out, err
		}
		out.Monitors[name] = m
	}
	return out, mrows.Err()
}

// FleetSoftware is one detection joined with its device, for the
// fleet-wide software overview.
type FleetSoftware struct {
	DeviceSoftware
	Hostname      string     `json:"hostname"`
	SiteID        uuid.UUID  `json:"site_id"`
	CustomerID    uuid.UUID  `json:"customer_id"`
	MonitorStatus string     `json:"monitor_status,omitempty"`
	MonitorError  string     `json:"monitor_error,omitempty"`
	MonitorAt     *time.Time `json:"monitor_collected_at,omitempty"`
}

// ListFleetSoftware returns detections across active devices, optionally
// filtered by software name. Authorization filtering is the caller's.
func ListFleetSoftware(ctx context.Context, tx pgx.Tx, name string) ([]FleetSoftware, error) {
	rows, err := tx.Query(ctx, `
		SELECT sw.device_id, sw.name, sw.display_name, sw.category, sw.active, sw.version,
		       sw.variants, sw.evidence, sw.monitor, sw.first_seen_at, sw.updated_at,
		       d.hostname, d.site_id, s.customer_id,
		       coalesce(m.status, ''), coalesce(m.error, ''), m.collected_at
		FROM device_software sw
		JOIN devices d ON d.id = sw.device_id
		JOIN sites s ON s.id = d.site_id
		LEFT JOIN device_monitors m ON m.device_id = sw.device_id AND m.name = sw.name
		WHERE d.status = 'active' AND ($1 = '' OR sw.name = $1)
		ORDER BY sw.name, d.hostname`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FleetSoftware{}
	for rows.Next() {
		var f FleetSoftware
		if err := rows.Scan(&f.DeviceID, &f.Name, &f.DisplayName, &f.Category, &f.Active, &f.Version,
			&f.Variants, &f.Evidence, &f.Monitor, &f.FirstSeenAt, &f.UpdatedAt,
			&f.Hostname, &f.SiteID, &f.CustomerID,
			&f.MonitorStatus, &f.MonitorError, &f.MonitorAt); err != nil {
			return nil, err
		}
		f.Installed = true
		out = append(out, f)
	}
	return out, rows.Err()
}

// loadEvalDiscovery attaches discovery state to the evaluation set:
// which software each device has installed (by the last report) and
// the latest monitor snapshots.
func loadEvalDiscovery(ctx context.Context, tx pgx.Tx, out []EvalDevice, idx map[uuid.UUID]int) error {
	rows, err := tx.Query(ctx, `
		SELECT dd.device_id, dd.ran_at, dd.rules,
		       coalesce(array_agg(sw.name) FILTER (WHERE sw.name IS NOT NULL), '{}')
		FROM device_discovery dd
		LEFT JOIN device_software sw ON sw.device_id = dd.device_id
		GROUP BY dd.device_id, dd.ran_at, dd.rules`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var deviceID uuid.UUID
		var ranAt time.Time
		var rules, installed []string
		if err := rows.Scan(&deviceID, &ranAt, &rules, &installed); err != nil {
			rows.Close()
			return err
		}
		if i, ok := idx[deviceID]; ok {
			out[i].DiscoveryRanAt = &ranAt
			out[i].DiscoveryRules = rules
			out[i].InstalledSoftware = installed
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	mrows, err := tx.Query(ctx, `SELECT device_id, name, status, error, data, collected_at FROM device_monitors`)
	if err != nil {
		return err
	}
	defer mrows.Close()
	for mrows.Next() {
		var deviceID uuid.UUID
		var name string
		var m MonitorSnapshot
		if err := mrows.Scan(&deviceID, &name, &m.Status, &m.Error, &m.Data, &m.CollectedAt); err != nil {
			return err
		}
		if i, ok := idx[deviceID]; ok {
			if out[i].Monitors == nil {
				out[i].Monitors = map[string]MonitorSnapshot{}
			}
			out[i].Monitors[name] = m
		}
	}
	return mrows.Err()
}

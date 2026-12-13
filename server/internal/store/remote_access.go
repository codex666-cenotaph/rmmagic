package store

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DefaultScreenConnectURL mirrors the column default in 0016_remote_access.
const DefaultScreenConnectURL = "https://help.knoworries.nl/Host#Access/All%20Machines/{$INVENTORY_NUMBER}"

// GetScreenConnectURL returns the tenant's ScreenConnect URL template
// ("" = disabled), or the default when none was saved.
func GetScreenConnectURL(ctx context.Context, tx pgx.Tx) (string, error) {
	var u string
	err := tx.QueryRow(ctx, `SELECT screenconnect_url FROM remote_access_settings`).Scan(&u)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultScreenConnectURL, nil
	}
	return u, err
}

func SaveScreenConnectURL(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, u string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO remote_access_settings (tenant_id, screenconnect_url) VALUES ($1, $2)
		ON CONFLICT (tenant_id) DO UPDATE SET screenconnect_url = EXCLUDED.screenconnect_url, updated_at = now()`,
		tenantID, u)
	return err
}

// ScreenConnect detection: the client registers a service named
// "ScreenConnect Client (<id>)" on Windows and "connectwisecontrol-<id>"
// or "screenconnect-<id>" on Linux.
// The flag is stored per services upload (device_services.screenconnect,
// see UpsertServices); the 0045 migration backfilled it with the same match.
func IsScreenConnectService(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "screenconnect") || strings.Contains(n, "connectwisecontrol")
}

// Remote access states for a device.
const (
	ScreenConnectInstalled = "installed"
	ScreenConnectMissing   = "missing"
	ScreenConnectUnknown   = "unknown" // no services inventory reported yet
)

// ScreenConnectStates maps devices with a services inventory to
// installed/missing; absent devices are unknown.
func ScreenConnectStates(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]string, error) {
	rows, err := tx.Query(ctx, `SELECT device_id, screenconnect, service_count FROM device_services`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]string{}
	for rows.Next() {
		var id uuid.UUID
		var found bool
		var n int
		if err := rows.Scan(&id, &found, &n); err != nil {
			return nil, err
		}
		out[id] = screenConnectState(found, n)
	}
	return out, rows.Err()
}

// ScreenConnectState returns one device's state.
func ScreenConnectState(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (string, error) {
	var found bool
	var n int
	err := tx.QueryRow(ctx, `SELECT screenconnect, service_count
		FROM device_services WHERE device_id = $1`, deviceID).Scan(&found, &n)
	if errors.Is(err, pgx.ErrNoRows) {
		return ScreenConnectUnknown, nil
	}
	if err != nil {
		return "", err
	}
	return screenConnectState(found, n), nil
}

func screenConnectState(found bool, services int) string {
	switch {
	case found:
		return ScreenConnectInstalled
	case services == 0:
		// Empty list: the OS collector reports nothing (e.g. macOS), so
		// absence proves nothing.
		return ScreenConnectUnknown
	default:
		return ScreenConnectMissing
	}
}

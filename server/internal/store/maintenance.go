package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Maintenance settings (0043_maintenance_settings).
const (
	// Agent versions kept per update channel; 0 keeps every version.
	DefaultKeepAgentVersions = 10
	MaxKeepAgentVersions     = 1000

	// Days offline before a device is decommissioned; 0 turns it off.
	DefaultDecommissionOfflineDays = 90
	MinDecommissionOfflineDays     = 7
	MaxDecommissionOfflineDays     = 3650
)

// GetKeepAgentVersions returns how many agent versions each channel keeps
// (global setting), the default when none was saved.
func GetKeepAgentVersions(ctx context.Context, tx pgx.Tx) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT keep_versions FROM agent_release_settings`).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultKeepAgentVersions, nil
	}
	return n, err
}

func SaveKeepAgentVersions(ctx context.Context, tx pgx.Tx, n int) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO agent_release_settings (id, keep_versions) VALUES (true, $1)
		ON CONFLICT (id) DO UPDATE SET keep_versions = EXCLUDED.keep_versions, updated_at = now()`, n)
	return err
}

// AgentReleaseCounts returns the number of releases (one per platform
// build) and distinct versions in the catalog.
func AgentReleaseCounts(ctx context.Context, tx pgx.Tx) (releases, versions int, err error) {
	err = tx.QueryRow(ctx,
		`SELECT count(*), count(DISTINCT (channel, version)) FROM agent_releases`).Scan(&releases, &versions)
	return
}

// PrunedRelease is a release removed from the catalog. BlobKey is set when
// its binary is no longer referenced by any remaining release, so the
// caller can delete it from storage.
type PrunedRelease struct {
	Channel, Version, OS, Arch string
	BlobKey                    string
}

// PruneAgentReleases trims the global catalog to the newest keep versions
// per channel (by when each version was registered). It never removes the
// newest build of a channel/os/arch, nor a version an active device runs
// or is being updated to (agent_versions_in_use). keep <= 0 does nothing.
func PruneAgentReleases(ctx context.Context, tx pgx.Tx, keep int) ([]PrunedRelease, error) {
	if keep <= 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		WITH ranked AS (
			SELECT channel, version,
			       row_number() OVER (PARTITION BY channel ORDER BY max(created_at) DESC) AS rn
			FROM agent_releases GROUP BY channel, version
		), newest AS (
			SELECT DISTINCT ON (channel, os, arch) id FROM agent_releases
			ORDER BY channel, os, arch, created_at DESC
		), in_use AS (
			SELECT v FROM agent_versions_in_use() AS v
		)
		DELETE FROM agent_releases r
		USING ranked k
		WHERE k.channel = r.channel AND k.version = r.version AND k.rn > $1
		  AND r.id NOT IN (SELECT id FROM newest)
		  AND r.version NOT IN (SELECT v FROM in_use)
		RETURNING r.channel, r.version, r.os, r.arch, COALESCE(r.storage_key, '')`, keep)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PrunedRelease, error) {
		var p PrunedRelease
		err := row.Scan(&p.Channel, &p.Version, &p.OS, &p.Arch, &p.BlobKey)
		return p, err
	})
	if err != nil {
		return nil, err
	}
	// Blobs are content-addressed: keep one another release still uses.
	for i := range out {
		if out[i].BlobKey == "" {
			continue
		}
		var used bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM agent_releases WHERE storage_key = $1)`, out[i].BlobKey).Scan(&used); err != nil {
			return nil, err
		}
		if used {
			out[i].BlobKey = ""
		}
	}
	return out, nil
}

// GetDecommissionOfflineDays returns the tenant's setting, the default
// when none was saved.
func GetDecommissionOfflineDays(ctx context.Context, tx pgx.Tx) (int, error) {
	var days int
	err := tx.QueryRow(ctx, `SELECT decommission_offline_days FROM device_maintenance_settings`).Scan(&days)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultDecommissionOfflineDays, nil
	}
	return days, err
}

func SaveDecommissionOfflineDays(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, days int) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO device_maintenance_settings (tenant_id, decommission_offline_days) VALUES ($1, $2)
		ON CONFLICT (tenant_id) DO UPDATE
		SET decommission_offline_days = EXCLUDED.decommission_offline_days, updated_at = now()`,
		tenantID, days)
	return err
}

// StaleDevice is an active device that hasn't been seen since before a
// cutoff (never-seen devices count from when they enrolled).
type StaleDevice struct {
	ID       uuid.UUID
	Hostname string
	LastSeen time.Time
}

// ListStaleDevices returns up to limit active devices last seen (or, never
// seen, enrolled) before cutoff, oldest first.
func ListStaleDevices(ctx context.Context, tx pgx.Tx, cutoff time.Time, limit int) ([]StaleDevice, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, hostname, COALESCE(last_seen_at, created_at) AS seen
		FROM devices
		WHERE status = 'active' AND COALESCE(last_seen_at, created_at) < $1
		ORDER BY seen
		LIMIT $2`, cutoff, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (StaleDevice, error) {
		var d StaleDevice
		err := row.Scan(&d.ID, &d.Hostname, &d.LastSeen)
		return d, err
	})
}

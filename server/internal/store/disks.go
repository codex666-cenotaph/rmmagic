package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Optical and image file systems are read-only and always report 100%
// used: a mounted (virtual) DVD drive, an ISO, a snap package. Their
// usage means nothing, so they never count toward disk alerts, the
// fleet's "fullest volume" or a device's disk charts.
var mediaFSTypes = map[string]bool{
	"cdfs": true, "udf": true, "iso9660": true, "cd9660": true, "squashfs": true,
}

// IsMediaFS reports whether fstype is an optical/image file system.
func IsMediaFS(fstype string) bool {
	return mediaFSTypes[strings.ToLower(strings.TrimSpace(fstype))]
}

// mediaMounts returns the mounts the device's hardware inventory lists
// on an optical/image file system. Agents that predate the agent-side
// filter send stats without fstype; the inventory still names it.
func mediaMounts(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (map[string]bool, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT data->'disks' FROM inventory_hw WHERE device_id = $1`, deviceID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && raw == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var disks []HardwareDisk
	if json.Unmarshal(raw, &disks) != nil {
		return nil, nil
	}
	out := map[string]bool{}
	for _, d := range disks {
		if IsMediaFS(d.FSType) {
			out[d.Mount] = true
		}
	}
	return out, nil
}

// filterMediaDisks drops optical/image volumes from a stats sample's
// disks array, by the sample's own fstype or by mounts the inventory
// marks as such. Anything it cannot parse is returned unchanged.
func filterMediaDisks(disks json.RawMessage, media map[string]bool) json.RawMessage {
	var items []map[string]json.RawMessage
	if len(disks) == 0 || json.Unmarshal(disks, &items) != nil {
		return disks
	}
	kept := make([]map[string]json.RawMessage, 0, len(items))
	for _, it := range items {
		var mount, fstype string
		_ = json.Unmarshal(it["mount"], &mount)
		_ = json.Unmarshal(it["fstype"], &fstype)
		if IsMediaFS(fstype) || media[mount] {
			continue
		}
		kept = append(kept, it)
	}
	if len(kept) == len(items) {
		return disks
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return disks
	}
	return out
}

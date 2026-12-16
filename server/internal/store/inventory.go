package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Hardware mirrors the agent's HW inventory payload; stored as one
// jsonb document per device.
type Hardware struct {
	Hostname        string         `json:"hostname"`
	Platform        string         `json:"platform"`
	PlatformVersion string         `json:"platform_version"`
	KernelVersion   string         `json:"kernel_version"`
	Virtualization  string         `json:"virtualization,omitempty"`
	CPUModel        string         `json:"cpu_model"`
	CPUCores        int            `json:"cpu_cores"`
	MemTotal        int64          `json:"mem_total"`
	Disks           []HardwareDisk `json:"disks"`
	NICs            []HardwareNIC  `json:"nics"`
	// Machine identity (DMI / machine-id), used to link the device to
	// its BMC for out-of-band hardware monitoring and to keep
	// collectors off cloud servers. Older agents leave them empty.
	SystemVendor string `json:"system_vendor,omitempty"`
	SystemModel  string `json:"system_model,omitempty"`
	SystemSerial string `json:"system_serial,omitempty"`
	SystemUUID   string `json:"system_uuid,omitempty"`
	MachineID    string `json:"machine_id,omitempty"`
	// Role facts for automatic server/workstation tags (docs/PACKS.md
	// "Server or workstation"); agents before automatic tags omit them.
	ProductType string `json:"product_type,omitempty"` // Windows: WinNT, ServerNT, LanmanNT
	ChassisType string `json:"chassis_type,omitempty"` // SMBIOS chassis type number (Linux)
	Graphical   *bool  `json:"graphical,omitempty"`    // Linux: default target is graphical.target
}

type HardwareDisk struct {
	Device string `json:"device"`
	Mount  string `json:"mount"`
	FSType string `json:"fstype"`
	Total  int64  `json:"total"`
}

type HardwareNIC struct {
	Name string   `json:"name"`
	MAC  string   `json:"mac"`
	IPs  []string `json:"ips"`
}

// SoftwarePackage is one installed package (dpkg/rpm).
type SoftwarePackage struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Arch        string `json:"arch,omitempty"`
	Vendor      string `json:"vendor,omitempty"`
	Source      string `json:"source,omitempty"`
	Category    string `json:"category,omitempty"`
	InstalledAt string `json:"installed_at,omitempty"`
}

// ServiceState is one systemd service and its current substate.
type ServiceState struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

func UpsertHardware(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, hw Hardware, collectedAt time.Time) error {
	data, err := json.Marshal(hw)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO inventory_hw (device_id, tenant_id, data, collected_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (device_id) DO UPDATE
		SET data = EXCLUDED.data, collected_at = EXCLUDED.collected_at, updated_at = now()`,
		deviceID, tenantID, data, collectedAt)
	return err
}

func UpsertSoftware(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, pkgs []SoftwarePackage, collectedAt time.Time) error {
	if pkgs == nil {
		pkgs = []SoftwarePackage{}
	}
	data, err := json.Marshal(pkgs)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO inventory_sw (device_id, tenant_id, packages, collected_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (device_id) DO UPDATE
		SET packages = EXCLUDED.packages, collected_at = EXCLUDED.collected_at, updated_at = now()`,
		deviceID, tenantID, data, collectedAt)
	if err != nil {
		return err
	}
	return ReplaceDevicePackages(ctx, tx, tenantID, deviceID, pkgs)
}

func UpsertServices(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, services []ServiceState) error {
	if services == nil {
		services = []ServiceState{}
	}
	data, err := json.Marshal(services)
	if err != nil {
		return err
	}
	// Whether ScreenConnect is installed is decided here, once per upload,
	// so device lists read a flag instead of scanning every service list.
	sc := false
	for _, s := range services {
		if IsScreenConnectService(s.Name) {
			sc = true
			break
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO device_services (device_id, tenant_id, services, updated_at, screenconnect, service_count)
		VALUES ($1, $2, $3, now(), $4, $5)
		ON CONFLICT (device_id) DO UPDATE
		SET services = EXCLUDED.services, updated_at = now(),
		    screenconnect = EXCLUDED.screenconnect, service_count = EXCLUDED.service_count`,
		deviceID, tenantID, data, sc, len(services))
	return err
}

// Inventory is the dashboard view: HW document, package list, and the
// latest service states, each with its own freshness timestamp.
type Inventory struct {
	HW                json.RawMessage
	HWCollectedAt     *time.Time
	Packages          json.RawMessage
	SWCollectedAt     *time.Time
	Services          json.RawMessage
	ServicesUpdatedAt *time.Time
}

func GetInventory(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (Inventory, error) {
	var inv Inventory
	err := tx.QueryRow(ctx,
		`SELECT data, collected_at FROM inventory_hw WHERE device_id = $1`, deviceID).
		Scan(&inv.HW, &inv.HWCollectedAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return inv, err
	}
	err = tx.QueryRow(ctx,
		`SELECT packages, collected_at FROM inventory_sw WHERE device_id = $1`, deviceID).
		Scan(&inv.Packages, &inv.SWCollectedAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return inv, err
	}
	err = tx.QueryRow(ctx,
		`SELECT services, updated_at FROM device_services WHERE device_id = $1`, deviceID).
		Scan(&inv.Services, &inv.ServicesUpdatedAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return inv, err
	}
	return inv, nil
}

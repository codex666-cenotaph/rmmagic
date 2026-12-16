// Package hardware defines the wire format between rmmcollector and the
// server: the hardware snapshot a collector builds from one BMC (HPE
// iLO via Redfish) and the target list the server hands a collector.
//
// The collector normalizes Redfish into this shape so the server never
// parses vendor documents and the alert evaluator works on a small,
// stable model.
package hardware

import (
	"time"

	"github.com/codex666-cenotaph/rmmagic/shared/credbox"
)

// Component kinds.
const (
	KindSystem            = "system"
	KindFan               = "fan"
	KindTemperature       = "temperature"
	KindPowerSupply       = "power_supply"
	KindDrive             = "drive"
	KindStorageController = "storage_controller"
	KindVolume            = "volume"
	KindMemory            = "memory"
	KindProcessor         = "processor"
)

// Kinds lists every component kind (validation, UI filters).
var Kinds = []string{
	KindSystem, KindFan, KindTemperature, KindPowerSupply, KindDrive,
	KindStorageController, KindVolume, KindMemory, KindProcessor,
}

// Redfish health values.
const (
	HealthOK       = "OK"
	HealthWarning  = "Warning"
	HealthCritical = "Critical"
)

// Snapshot is one poll of one target. Error non-empty means the poll
// failed (BMC unreachable, login refused, certificate mismatch); the
// rest may then be empty.
type Snapshot struct {
	TargetID    string    `json:"target_id"`
	CollectedAt time.Time `json:"collected_at"`
	Error       string    `json:"error,omitempty"`
	// ObservedFingerprint is the SHA-256 (lowercase hex) of the BMC's
	// leaf certificate as seen by the collector. Reported on every
	// poll so an administrator can pin it for a new target.
	ObservedFingerprint string `json:"observed_fingerprint,omitempty"`

	System     System      `json:"system"`
	BMC        BMC         `json:"bmc"`
	Components []Component `json:"components,omitempty"`
	Events     []Event     `json:"events,omitempty"`
	Firmware   []Firmware  `json:"firmware,omitempty"`
}

// System is Redfish Systems/1.
type System struct {
	Manufacturer   string  `json:"manufacturer,omitempty"`
	Model          string  `json:"model,omitempty"`
	SerialNumber   string  `json:"serial_number,omitempty"`
	UUID           string  `json:"uuid,omitempty"`
	SKU            string  `json:"sku,omitempty"`
	HostName       string  `json:"host_name,omitempty"`
	BIOSVersion    string  `json:"bios_version,omitempty"`
	PowerState     string  `json:"power_state,omitempty"`
	Health         string  `json:"health,omitempty"`
	HealthRollup   string  `json:"health_rollup,omitempty"`
	MemoryGiB      float64 `json:"memory_gib,omitempty"`
	ProcessorCount int     `json:"processor_count,omitempty"`
	ProcessorModel string  `json:"processor_model,omitempty"`
}

// BMC is Redfish Managers/1.
type BMC struct {
	Model           string `json:"model,omitempty"`
	FirmwareVersion string `json:"firmware_version,omitempty"`
}

// Component is one sensor or part with a Redfish Status.
type Component struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Health string `json:"health,omitempty"` // OK, Warning, Critical, "" (unknown)
	State  string `json:"state,omitempty"`  // Enabled, Absent, Disabled, ...
	// Reading is the current value (°C, RPM or %, W) when the kind has
	// one; Units names it.
	Reading *float64 `json:"reading,omitempty"`
	Units   string   `json:"units,omitempty"`
	// Upper thresholds where Redfish reports them.
	UpperCritical *float64 `json:"upper_critical,omitempty"`
	UpperFatal    *float64 `json:"upper_fatal,omitempty"`
	// Detail is a short description (model, capacity, location).
	Detail string `json:"detail,omitempty"`
}

// Event is one Integrated Management Log entry.
type Event struct {
	ID       string    `json:"id"`
	Created  time.Time `json:"created"`
	Severity string    `json:"severity"` // OK, Warning, Critical
	Message  string    `json:"message"`
	// Repaired is HPE's Oem.Hpe.Repaired flag: the condition was
	// marked as fixed in the IML.
	Repaired bool `json:"repaired,omitempty"`
}

// Firmware is one FirmwareInventory entry.
type Firmware struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Target is one BMC as the server hands it to its collector.
type Target struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Address  string `json:"address"` // host or host:port, HTTPS
	Username string `json:"username,omitempty"`
	// PasswordBox is the password sealed to the collector's X-Wing key
	// (HPKE, shared/credbox, associated data PasswordAD), base64. Absent
	// while TLSFingerprint is empty: credentials are never sent to an
	// unpinned BMC.
	PasswordBox    string `json:"password_box,omitempty"`
	TLSFingerprint string `json:"tls_fingerprint,omitempty"`
	PollIntervalS  int    `json:"poll_interval_s"`
}

// TargetsResponse is GET /collector/v1/targets.
type TargetsResponse struct {
	Targets []Target `json:"targets"`
}

// SnapshotsRequest is POST /collector/v1/snapshots.
type SnapshotsRequest struct {
	Version   string     `json:"version,omitempty"`
	Snapshots []Snapshot `json:"snapshots"`
}

// Limits on what a collector may upload.
const (
	MaxSnapshotsPerRequest = 50
	MaxComponents          = 500
	MaxEvents              = 100
	MaxFirmware            = 200
)

// EnrollRequest is POST /collector/v1/enroll.
type EnrollRequest struct {
	Token     string `json:"token"`
	Hostname  string `json:"hostname"`
	MachineID string `json:"machine_id"` // /etc/machine-id
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Version   string `json:"version"`
	Pubkey    string `json:"pubkey"`     // base64 hybrid Ed25519 + ML-DSA-65 public key (request signatures)
	BoxPubkey string `json:"box_pubkey"` // base64 X-Wing public key (credential sealing, shared/credbox)
}

// EnrollResponse answers an enrollment.
type EnrollResponse struct {
	CollectorID string `json:"collector_id"`
	// TenantID is part of the associated data BMC passwords are sealed
	// with (PasswordAD); the collector keeps it in its identity.
	TenantID string `json:"tenant_id"`
}

// PasswordAD is the associated data a BMC password is sealed with: it
// binds the sealed value to its tenant, collector and target, so it
// cannot be replayed for another target or collector.
func PasswordAD(tenantID, collectorID, targetID string) []byte {
	return credbox.AD("bmc-password", tenantID, collectorID, targetID)
}

// Request signing headers (hybrid signature over collector id, method,
// request URI, timestamp and body hash — see shared/devicesig).
const (
	HeaderCollectorID = "X-Collector-Id"
	HeaderTimestamp   = "X-Timestamp"
	HeaderSignature   = "X-Signature"
	// HeaderClientTLS: "<protocol>; <group>" as the collector's TLS stack
	// negotiated it (informational; the server's own view wins).
	HeaderClientTLS = "X-Client-TLS"
)

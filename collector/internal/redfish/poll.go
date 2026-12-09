package redfish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

type link struct {
	ID string `json:"@odata.id"`
}

type status struct {
	Health       string `json:"Health"`
	HealthRollup string `json:"HealthRollup"`
	State        string `json:"State"`
}

type collection struct {
	Members []json.RawMessage `json:"Members"`
}

type root struct {
	Systems       link `json:"Systems"`
	Managers      link `json:"Managers"`
	Chassis       link `json:"Chassis"`
	UpdateService link `json:"UpdateService"`
}

type system struct {
	Manufacturer  string `json:"Manufacturer"`
	Model         string `json:"Model"`
	SerialNumber  string `json:"SerialNumber"`
	UUID          string `json:"UUID"`
	SKU           string `json:"SKU"`
	HostName      string `json:"HostName"`
	BiosVersion   string `json:"BiosVersion"`
	PowerState    string `json:"PowerState"`
	Status        status `json:"Status"`
	MemorySummary struct {
		TotalSystemMemoryGiB float64 `json:"TotalSystemMemoryGiB"`
	} `json:"MemorySummary"`
	ProcessorSummary struct {
		Count int    `json:"Count"`
		Model string `json:"Model"`
	} `json:"ProcessorSummary"`
	Storage     link `json:"Storage"`
	Memory      link `json:"Memory"`
	Processors  link `json:"Processors"`
	LogServices link `json:"LogServices"`
	Oem         struct {
		Hpe struct {
			Links struct {
				SmartStorage link `json:"SmartStorage"`
			} `json:"Links"`
		} `json:"Hpe"`
	} `json:"Oem"`
}

// Poll reads the BMC and builds a snapshot. Only a failure to read the
// system itself is an error; missing sub-resources are skipped (older
// firmware, other vendors).
func (c *Client) Poll(ctx context.Context) (hardware.Snapshot, error) {
	snap := hardware.Snapshot{CollectedAt: time.Now().UTC()}
	var r root
	if err := c.Get(ctx, "/redfish/v1/", &r); err != nil {
		return snap, err
	}
	sysURI, err := c.firstMember(ctx, orDefault(r.Systems.ID, "/redfish/v1/Systems/"))
	if err != nil {
		return snap, fmt.Errorf("systems: %w", err)
	}
	var sys system
	if err := c.Get(ctx, sysURI, &sys); err != nil {
		return snap, fmt.Errorf("system: %w", err)
	}
	snap.System = hardware.System{
		Manufacturer: sys.Manufacturer, Model: sys.Model, SerialNumber: strings.TrimSpace(sys.SerialNumber),
		UUID: strings.ToLower(sys.UUID), SKU: sys.SKU, HostName: sys.HostName, BIOSVersion: sys.BiosVersion,
		PowerState: sys.PowerState, Health: sys.Status.Health, HealthRollup: sys.Status.HealthRollup,
		MemoryGiB: sys.MemorySummary.TotalSystemMemoryGiB, ProcessorCount: sys.ProcessorSummary.Count,
		ProcessorModel: sys.ProcessorSummary.Model,
	}
	snap.Components = append(snap.Components, hardware.Component{
		Kind: hardware.KindSystem, Name: "System", Health: sys.Status.Health, State: sys.Status.State,
		Detail: strings.TrimSpace(sys.Manufacturer + " " + sys.Model),
	})

	if mgr, err := c.firstMember(ctx, orDefault(r.Managers.ID, "/redfish/v1/Managers/")); err == nil {
		var m struct {
			Model           string `json:"Model"`
			FirmwareVersion string `json:"FirmwareVersion"`
		}
		if c.Get(ctx, mgr, &m) == nil {
			snap.BMC = hardware.BMC{Model: m.Model, FirmwareVersion: m.FirmwareVersion}
		}
	}
	if ch, err := c.firstMember(ctx, orDefault(r.Chassis.ID, "/redfish/v1/Chassis/")); err == nil {
		c.thermalAndPower(ctx, ch, &snap)
	}
	c.storage(ctx, sys, &snap)
	c.memory(ctx, sys.Memory.ID, &snap)
	c.processors(ctx, sys.Processors.ID, &snap)
	c.iml(ctx, sys.LogServices.ID, &snap)
	c.firmware(ctx, r.UpdateService.ID, &snap)

	if len(snap.Components) > hardware.MaxComponents {
		snap.Components = snap.Components[:hardware.MaxComponents]
	}
	return snap, nil
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (c *Client) firstMember(ctx context.Context, coll string) (string, error) {
	var col struct {
		Members []link `json:"Members"`
	}
	if err := c.Get(ctx, coll, &col); err != nil {
		return "", err
	}
	if len(col.Members) == 0 || col.Members[0].ID == "" {
		return "", errors.New("empty collection")
	}
	return col.Members[0].ID, nil
}

// maxMembers bounds per-collection member fetches.
const maxMembers = 128

// members returns the full documents of a collection: inline when the
// BMC honours $expand, else fetched one by one.
func (c *Client) members(ctx context.Context, coll string) []json.RawMessage {
	if coll == "" {
		return nil
	}
	sep := "?"
	if strings.Contains(coll, "?") {
		sep = "&"
	}
	var col collection
	if err := c.Get(ctx, coll+sep+"$expand=.", &col); err != nil {
		if err := c.Get(ctx, coll, &col); err != nil {
			return nil
		}
	}
	out := make([]json.RawMessage, 0, len(col.Members))
	for i, m := range col.Members {
		if i >= maxMembers {
			break
		}
		var probe map[string]json.RawMessage
		if json.Unmarshal(m, &probe) != nil {
			continue
		}
		if len(probe) > 1 { // expanded
			out = append(out, m)
			continue
		}
		var l link
		if json.Unmarshal(m, &l) != nil || l.ID == "" {
			continue
		}
		var doc json.RawMessage
		if c.Get(ctx, l.ID, &doc) == nil {
			out = append(out, doc)
		}
	}
	return out
}

func (c *Client) thermalAndPower(ctx context.Context, chassisURI string, snap *hardware.Snapshot) {
	var ch struct {
		Thermal link `json:"Thermal"`
		Power   link `json:"Power"`
	}
	if c.Get(ctx, chassisURI, &ch) != nil {
		return
	}
	var th struct {
		Fans []struct {
			Name         string   `json:"Name"`
			FanName      string   `json:"FanName"`
			Reading      *float64 `json:"Reading"`
			ReadingUnits string   `json:"ReadingUnits"`
			Status       status   `json:"Status"`
		} `json:"Fans"`
		Temperatures []struct {
			Name                   string   `json:"Name"`
			ReadingCelsius         *float64 `json:"ReadingCelsius"`
			UpperThresholdCritical *float64 `json:"UpperThresholdCritical"`
			UpperThresholdFatal    *float64 `json:"UpperThresholdFatal"`
			PhysicalContext        string   `json:"PhysicalContext"`
			Status                 status   `json:"Status"`
		} `json:"Temperatures"`
	}
	if c.Get(ctx, orDefault(ch.Thermal.ID, chassisURI+"/Thermal"), &th) == nil {
		for _, f := range th.Fans {
			name := orDefault(f.Name, f.FanName)
			snap.Components = append(snap.Components, hardware.Component{
				Kind: hardware.KindFan, Name: name, Health: f.Status.Health, State: f.Status.State,
				Reading: f.Reading, Units: orDefault(f.ReadingUnits, "%"),
			})
		}
		for _, t := range th.Temperatures {
			if strings.EqualFold(t.Status.State, "Absent") {
				continue
			}
			snap.Components = append(snap.Components, hardware.Component{
				Kind: hardware.KindTemperature, Name: t.Name, Health: t.Status.Health, State: t.Status.State,
				Reading: t.ReadingCelsius, Units: "Cel", UpperCritical: t.UpperThresholdCritical,
				UpperFatal: t.UpperThresholdFatal, Detail: t.PhysicalContext,
			})
		}
	}
	var pw struct {
		PowerSupplies []struct {
			Name                 string   `json:"Name"`
			Model                string   `json:"Model"`
			SerialNumber         string   `json:"SerialNumber"`
			PowerCapacityWatts   *float64 `json:"PowerCapacityWatts"`
			LastPowerOutputWatts *float64 `json:"LastPowerOutputWatts"`
			Status               status   `json:"Status"`
		} `json:"PowerSupplies"`
	}
	if c.Get(ctx, orDefault(ch.Power.ID, chassisURI+"/Power"), &pw) == nil {
		for i, p := range pw.PowerSupplies {
			name := p.Name
			if name == "" {
				name = fmt.Sprintf("Power Supply %d", i+1)
			}
			detail := p.Model
			if p.PowerCapacityWatts != nil {
				detail = strings.TrimSpace(fmt.Sprintf("%s %gW", detail, *p.PowerCapacityWatts))
			}
			snap.Components = append(snap.Components, hardware.Component{
				Kind: hardware.KindPowerSupply, Name: name, Health: p.Status.Health, State: p.Status.State,
				Reading: p.LastPowerOutputWatts, Units: unitsIf(p.LastPowerOutputWatts, "W"), Detail: detail,
			})
		}
	}
}

func unitsIf(v *float64, u string) string {
	if v == nil {
		return ""
	}
	return u
}

func gib(bytes float64) string {
	if bytes <= 0 {
		return ""
	}
	return fmt.Sprintf("%.0f GB", bytes/1e9)
}

func (c *Client) storage(ctx context.Context, sys system, snap *hardware.Snapshot) {
	found := false
	for _, raw := range c.members(ctx, sys.Storage.ID) {
		var st struct {
			ID                 string `json:"Id"`
			Name               string `json:"Name"`
			Status             status `json:"Status"`
			StorageControllers []struct {
				Name   string `json:"Name"`
				Model  string `json:"Model"`
				Status status `json:"Status"`
			} `json:"StorageControllers"`
			Drives  []link `json:"Drives"`
			Volumes link   `json:"Volumes"`
		}
		if json.Unmarshal(raw, &st) != nil {
			continue
		}
		found = true
		if len(st.StorageControllers) == 0 {
			snap.Components = append(snap.Components, hardware.Component{
				Kind: hardware.KindStorageController, Name: orDefault(st.Name, st.ID),
				Health: st.Status.Health, State: st.Status.State,
			})
		}
		for _, sc := range st.StorageControllers {
			snap.Components = append(snap.Components, hardware.Component{
				Kind: hardware.KindStorageController, Name: orDefault(sc.Name, st.Name),
				Health: sc.Status.Health, State: sc.Status.State, Detail: sc.Model,
			})
		}
		for i, d := range st.Drives {
			if i >= maxMembers {
				break
			}
			var dr struct {
				Name             string  `json:"Name"`
				Model            string  `json:"Model"`
				MediaType        string  `json:"MediaType"`
				CapacityBytes    float64 `json:"CapacityBytes"`
				Status           status  `json:"Status"`
				PhysicalLocation struct {
					PartLocation struct {
						ServiceLabel string `json:"ServiceLabel"`
					} `json:"PartLocation"`
				} `json:"PhysicalLocation"`
			}
			if c.Get(ctx, d.ID, &dr) != nil {
				continue
			}
			name := orDefault(dr.PhysicalLocation.PartLocation.ServiceLabel, dr.Name)
			snap.Components = append(snap.Components, hardware.Component{
				Kind: hardware.KindDrive, Name: name, Health: dr.Status.Health, State: dr.Status.State,
				Detail: strings.TrimSpace(strings.Join([]string{dr.Model, dr.MediaType, gib(dr.CapacityBytes)}, " ")),
			})
		}
		for _, vraw := range c.members(ctx, st.Volumes.ID) {
			var v struct {
				Name          string  `json:"Name"`
				RAIDType      string  `json:"RAIDType"`
				CapacityBytes float64 `json:"CapacityBytes"`
				Status        status  `json:"Status"`
			}
			if json.Unmarshal(vraw, &v) == nil {
				snap.Components = append(snap.Components, hardware.Component{
					Kind: hardware.KindVolume, Name: v.Name, Health: v.Status.Health, State: v.Status.State,
					Detail: strings.TrimSpace(v.RAIDType + " " + gib(v.CapacityBytes)),
				})
			}
		}
	}
	if !found && sys.Oem.Hpe.Links.SmartStorage.ID != "" {
		c.smartStorage(ctx, sys.Oem.Hpe.Links.SmartStorage.ID, snap)
	}
}

// smartStorage reads HPE Smart Array controllers on iLO 5 systems that
// don't expose them through the standard Storage resource.
func (c *Client) smartStorage(ctx context.Context, uri string, snap *hardware.Snapshot) {
	var ss struct {
		Links struct {
			ArrayControllers link `json:"ArrayControllers"`
		} `json:"Links"`
	}
	if c.Get(ctx, uri, &ss) != nil {
		return
	}
	for _, raw := range c.members(ctx, ss.Links.ArrayControllers.ID) {
		var ac struct {
			Model    string `json:"Model"`
			Location string `json:"Location"`
			Status   status `json:"Status"`
			Links    struct {
				PhysicalDrives link `json:"PhysicalDrives"`
				LogicalDrives  link `json:"LogicalDrives"`
			} `json:"Links"`
		}
		if json.Unmarshal(raw, &ac) != nil {
			continue
		}
		snap.Components = append(snap.Components, hardware.Component{
			Kind: hardware.KindStorageController, Name: strings.TrimSpace(ac.Model + " " + ac.Location),
			Health: ac.Status.Health, State: ac.Status.State,
		})
		for _, draw := range c.members(ctx, ac.Links.PhysicalDrives.ID) {
			var d struct {
				Model      string  `json:"Model"`
				Location   string  `json:"Location"`
				MediaType  string  `json:"MediaType"`
				CapacityGB float64 `json:"CapacityGB"`
				Status     status  `json:"Status"`
			}
			if json.Unmarshal(draw, &d) == nil {
				snap.Components = append(snap.Components, hardware.Component{
					Kind: hardware.KindDrive, Name: "Drive " + d.Location, Health: d.Status.Health, State: d.Status.State,
					Detail: strings.TrimSpace(strings.Join([]string{d.Model, d.MediaType, gib(d.CapacityGB * 1e9)}, " ")),
				})
			}
		}
		for _, lraw := range c.members(ctx, ac.Links.LogicalDrives.ID) {
			var l struct {
				LogicalDriveName   string `json:"LogicalDriveName"`
				LogicalDriveNumber int    `json:"LogicalDriveNumber"`
				Raid               string `json:"Raid"`
				Status             status `json:"Status"`
			}
			if json.Unmarshal(lraw, &l) == nil {
				snap.Components = append(snap.Components, hardware.Component{
					Kind: hardware.KindVolume, Name: orDefault(l.LogicalDriveName, fmt.Sprintf("Logical Drive %d", l.LogicalDriveNumber)),
					Health: l.Status.Health, State: l.Status.State, Detail: strings.TrimSpace("RAID " + l.Raid),
				})
			}
		}
	}
}

func (c *Client) memory(ctx context.Context, uri string, snap *hardware.Snapshot) {
	for _, raw := range c.members(ctx, uri) {
		var m struct {
			Name          string `json:"Name"`
			DeviceLocator string `json:"DeviceLocator"`
			CapacityMiB   int    `json:"CapacityMiB"`
			Status        status `json:"Status"`
		}
		if json.Unmarshal(raw, &m) != nil || strings.EqualFold(m.Status.State, "Absent") {
			continue
		}
		detail := ""
		if m.CapacityMiB > 0 {
			detail = fmt.Sprintf("%d GiB", m.CapacityMiB/1024)
		}
		snap.Components = append(snap.Components, hardware.Component{
			Kind: hardware.KindMemory, Name: orDefault(m.DeviceLocator, m.Name),
			Health: m.Status.Health, State: m.Status.State, Detail: detail,
		})
	}
}

func (c *Client) processors(ctx context.Context, uri string, snap *hardware.Snapshot) {
	for _, raw := range c.members(ctx, uri) {
		var p struct {
			Name       string `json:"Name"`
			Socket     string `json:"Socket"`
			Model      string `json:"Model"`
			TotalCores int    `json:"TotalCores"`
			Status     status `json:"Status"`
		}
		if json.Unmarshal(raw, &p) != nil || strings.EqualFold(p.Status.State, "Absent") {
			continue
		}
		detail := p.Model
		if p.TotalCores > 0 {
			detail = fmt.Sprintf("%s (%d cores)", p.Model, p.TotalCores)
		}
		snap.Components = append(snap.Components, hardware.Component{
			Kind: hardware.KindProcessor, Name: orDefault(p.Socket, p.Name),
			Health: p.Status.Health, State: p.Status.State, Detail: strings.TrimSpace(detail),
		})
	}
}

// iml reads HPE's Integrated Management Log (falls back to any log
// service named IML or SEL). Informational entries are dropped; the
// newest MaxEvents warnings/criticals are kept.
func (c *Client) iml(ctx context.Context, uri string, snap *hardware.Snapshot) {
	var entriesURI string
	for _, raw := range c.members(ctx, uri) {
		var ls struct {
			ID      string `json:"Id"`
			Entries link   `json:"Entries"`
		}
		if json.Unmarshal(raw, &ls) != nil {
			continue
		}
		if strings.EqualFold(ls.ID, "IML") || (entriesURI == "" && strings.EqualFold(ls.ID, "SEL")) {
			entriesURI = ls.Entries.ID
		}
	}
	if entriesURI == "" {
		return
	}
	var col collection
	if err := c.Get(ctx, entriesURI+"?$expand=.", &col); err != nil {
		if c.Get(ctx, entriesURI, &col) != nil {
			return
		}
	}
	for _, raw := range col.Members {
		var e struct {
			ID       string    `json:"Id"`
			Created  time.Time `json:"Created"`
			Severity string    `json:"Severity"`
			Message  string    `json:"Message"`
			Oem      struct {
				Hpe struct {
					Repaired bool `json:"Repaired"`
				} `json:"Hpe"`
			} `json:"Oem"`
		}
		if json.Unmarshal(raw, &e) != nil || e.ID == "" {
			continue
		}
		if !strings.EqualFold(e.Severity, "Warning") && !strings.EqualFold(e.Severity, "Critical") {
			continue
		}
		snap.Events = append(snap.Events, hardware.Event{
			ID: e.ID, Created: e.Created, Severity: e.Severity, Message: e.Message, Repaired: e.Oem.Hpe.Repaired,
		})
	}
	sort.SliceStable(snap.Events, func(i, j int) bool { return snap.Events[i].Created.After(snap.Events[j].Created) })
	if len(snap.Events) > hardware.MaxEvents {
		snap.Events = snap.Events[:hardware.MaxEvents]
	}
}

func (c *Client) firmware(ctx context.Context, updateService string, snap *hardware.Snapshot) {
	var us struct {
		FirmwareInventory link `json:"FirmwareInventory"`
	}
	if updateService == "" || c.Get(ctx, updateService, &us) != nil {
		return
	}
	for _, raw := range c.members(ctx, us.FirmwareInventory.ID) {
		var f struct {
			Name    string `json:"Name"`
			Version string `json:"Version"`
		}
		if json.Unmarshal(raw, &f) == nil && f.Name != "" {
			snap.Firmware = append(snap.Firmware, hardware.Firmware{Name: f.Name, Version: f.Version})
		}
		if len(snap.Firmware) >= hardware.MaxFirmware {
			break
		}
	}
}

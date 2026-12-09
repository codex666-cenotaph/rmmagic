package redfish

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeILO is a minimal iLO 5 Redfish tree.
type fakeILO struct {
	mu       sync.Mutex
	logins   int
	logouts  int
	expanded int
	token    string
	// expireOnce makes the next authenticated GET answer 401.
	expireOnce bool
}

var docs = map[string]any{
	"/redfish/v1/": map[string]any{
		"Systems": map[string]any{"@odata.id": "/redfish/v1/Systems/"}, "Managers": map[string]any{"@odata.id": "/redfish/v1/Managers/"},
		"Chassis": map[string]any{"@odata.id": "/redfish/v1/Chassis/"}, "UpdateService": map[string]any{"@odata.id": "/redfish/v1/UpdateService/"},
	},
	"/redfish/v1/Systems/":  map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1/"}}},
	"/redfish/v1/Managers/": map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Managers/1/"}}},
	"/redfish/v1/Chassis/":  map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Chassis/1/"}}},
	"/redfish/v1/Systems/1/": map[string]any{
		"Manufacturer": "HPE", "Model": "ProLiant DL380 Gen10", "SerialNumber": "CZJ1234ABC ",
		"UUID": "30393137-3136-5A43-4A31-323334414243", "PowerState": "On", "BiosVersion": "U30 v2.80",
		"Status":           map[string]any{"Health": "Warning", "HealthRollup": "Critical", "State": "Enabled"},
		"MemorySummary":    map[string]any{"TotalSystemMemoryGiB": 256},
		"ProcessorSummary": map[string]any{"Count": 2, "Model": "Intel(R) Xeon(R) Gold 6230"},
		"Storage":          map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage/"},
		"Memory":           map[string]any{"@odata.id": "/redfish/v1/Systems/1/Memory/"},
		"Processors":       map[string]any{"@odata.id": "/redfish/v1/Systems/1/Processors/"},
		"LogServices":      map[string]any{"@odata.id": "/redfish/v1/Systems/1/LogServices/"},
	},
	"/redfish/v1/Managers/1/": map[string]any{"Model": "iLO 5", "FirmwareVersion": "iLO 5 v3.10"},
	"/redfish/v1/Chassis/1/": map[string]any{
		"Thermal": map[string]any{"@odata.id": "/redfish/v1/Chassis/1/Thermal/"},
		"Power":   map[string]any{"@odata.id": "/redfish/v1/Chassis/1/Power/"},
	},
	"/redfish/v1/Chassis/1/Thermal/": map[string]any{
		"Fans": []any{
			map[string]any{"Name": "Fan 1", "Reading": 23, "ReadingUnits": "Percent", "Status": map[string]any{"Health": "OK", "State": "Enabled"}},
			map[string]any{"Name": "Fan 3", "Reading": 0, "ReadingUnits": "Percent", "Status": map[string]any{"Health": "Critical", "State": "Enabled"}},
		},
		"Temperatures": []any{
			map[string]any{"Name": "01-Inlet Ambient", "ReadingCelsius": 22, "UpperThresholdCritical": 42, "UpperThresholdFatal": 47,
				"Status": map[string]any{"Health": "OK", "State": "Enabled"}},
			map[string]any{"Name": "12-P2 DIMM 7-12", "Status": map[string]any{"State": "Absent"}},
		},
	},
	"/redfish/v1/Chassis/1/Power/": map[string]any{
		"PowerSupplies": []any{
			map[string]any{"Name": "HpeServerPowerSupply", "Model": "865414-B21", "PowerCapacityWatts": 800, "LastPowerOutputWatts": 212,
				"Status": map[string]any{"Health": "OK", "State": "Enabled"}},
			map[string]any{"Model": "865414-B21", "Status": map[string]any{"Health": "Warning", "State": "Enabled"}},
		},
	},
	"/redfish/v1/Systems/1/Storage/": map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage/DE00A000/"}}},
	"/redfish/v1/Systems/1/Storage/DE00A000/": map[string]any{
		"Id": "DE00A000", "Name": "HPE Smart Array P408i-a",
		"StorageControllers": []any{map[string]any{"Name": "HPE Smart Array P408i-a SR Gen10", "Model": "P408i-a",
			"Status": map[string]any{"Health": "OK", "State": "Enabled"}}},
		"Drives":  []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage/DE00A000/Drives/0/"}},
		"Volumes": map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage/DE00A000/Volumes/"},
	},
	"/redfish/v1/Systems/1/Storage/DE00A000/Drives/0/": map[string]any{
		"Name": "Drive 0", "Model": "MZ7KH960HAJR", "MediaType": "SSD", "CapacityBytes": 960197124096,
		"PhysicalLocation": map[string]any{"PartLocation": map[string]any{"ServiceLabel": "Slot=0:Port=1I:Box=1:Bay=1"}},
		"Status":           map[string]any{"Health": "Critical", "State": "Enabled"},
	},
	"/redfish/v1/Systems/1/Storage/DE00A000/Volumes/": map[string]any{"Members": []any{
		map[string]any{"Name": "Logical Drive 1", "RAIDType": "RAID1", "CapacityBytes": 960000000000,
			"Status": map[string]any{"Health": "Warning", "State": "Enabled"}},
	}},
	"/redfish/v1/Systems/1/Memory/": map[string]any{"Members": []any{
		map[string]any{"@odata.id": "/redfish/v1/Systems/1/Memory/proc1dimm1/"},
		map[string]any{"@odata.id": "/redfish/v1/Systems/1/Memory/proc1dimm2/"},
	}},
	"/redfish/v1/Systems/1/Memory/proc1dimm1/": map[string]any{"DeviceLocator": "PROC 1 DIMM 1", "CapacityMiB": 32768,
		"Status": map[string]any{"Health": "OK", "State": "Enabled"}},
	"/redfish/v1/Systems/1/Memory/proc1dimm2/": map[string]any{"DeviceLocator": "PROC 1 DIMM 2", "Status": map[string]any{"State": "Absent"}},
	"/redfish/v1/Systems/1/Processors/": map[string]any{"Members": []any{
		map[string]any{"Socket": "Proc 1", "Model": "Intel(R) Xeon(R) Gold 6230", "TotalCores": 20,
			"Status": map[string]any{"Health": "OK", "State": "Enabled"}},
	}},
	"/redfish/v1/Systems/1/LogServices/": map[string]any{"Members": []any{
		map[string]any{"Id": "IEL", "Entries": map[string]any{"@odata.id": "/redfish/v1/Managers/1/LogServices/IEL/Entries/"}},
		map[string]any{"Id": "IML", "Entries": map[string]any{"@odata.id": "/redfish/v1/Systems/1/LogServices/IML/Entries/"}},
	}},
	"/redfish/v1/Systems/1/LogServices/IML/Entries/": map[string]any{"Members": []any{
		map[string]any{"Id": "1", "Created": "2026-11-01T10:00:00Z", "Severity": "OK", "Message": "Firmware flashed"},
		map[string]any{"Id": "2", "Created": "2026-11-02T10:00:00Z", "Severity": "Critical", "Message": "Uncorrectable Memory Error",
			"Oem": map[string]any{"Hpe": map[string]any{"Repaired": true}}},
		map[string]any{"Id": "3", "Created": "2026-12-01T10:00:00Z", "Severity": "Warning", "Message": "Power Supply Failure"},
	}},
	"/redfish/v1/UpdateService/": map[string]any{"FirmwareInventory": map[string]any{"@odata.id": "/redfish/v1/UpdateService/FirmwareInventory/"}},
	"/redfish/v1/UpdateService/FirmwareInventory/": map[string]any{"Members": []any{
		map[string]any{"Name": "iLO 5", "Version": "3.10 Jun 05 2026"},
		map[string]any{"Name": "System ROM", "Version": "U30 v2.80"},
	}},
}

func (f *fakeILO) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == "POST" && r.URL.Path == "/redfish/v1/SessionService/Sessions/":
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["UserName"] != "rmm-monitor" || body["Password"] != "pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.logins++
		f.token = "tok" + strings.Repeat("x", f.logins)
		w.Header().Set("X-Auth-Token", f.token)
		w.Header().Set("Location", "https://"+r.Host+"/redfish/v1/SessionService/Sessions/admin1/")
		w.WriteHeader(http.StatusCreated)
		return
	case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/redfish/v1/SessionService/Sessions/"):
		if r.Header.Get("X-Auth-Token") == f.token {
			f.logouts++
		}
		return
	case r.Method != "GET":
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("X-Auth-Token") == "" || r.Header.Get("X-Auth-Token") != f.token || f.expireOnce {
		f.expireOnce = false
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	doc, ok := docs[r.URL.Path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.URL.Query().Get("$expand") != "" {
		f.expanded++
	}
	_ = json.NewEncoder(w).Encode(doc)
}

func startILO(t *testing.T) (*fakeILO, string, string) {
	t.Helper()
	f := &fakeILO{}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "https://")
	return f, addr, FingerprintOf(srv.Certificate().Raw)
}

func TestFingerprint(t *testing.T) {
	_, addr, want := startILO(t)
	got, err := Fingerprint(context.Background(), addr)
	if err != nil || got != want {
		t.Fatalf("Fingerprint = %q, %v; want %q", got, err, want)
	}
}

func TestPinningSendsNoCredentials(t *testing.T) {
	f, addr, fp := startILO(t)
	for _, pin := range []string{"", strings.Repeat("00", 32)} {
		c := New(addr, pin, "rmm-monitor", "pw")
		_, err := c.Poll(context.Background())
		want := ErrFingerprintMismatch
		if pin == "" {
			want = ErrNotPinned
		}
		if !errors.Is(err, want) {
			t.Fatalf("pin %q: err = %v, want %v", pin, err, want)
		}
		if c.Observed() != fp {
			t.Fatalf("observed = %q, want %q", c.Observed(), fp)
		}
	}
	if f.logins != 0 {
		t.Fatalf("credentials were sent to an unverified BMC (%d logins)", f.logins)
	}
}

func TestPoll(t *testing.T) {
	f, addr, fp := startILO(t)
	c := New(addr, strings.ToUpper(fp), "rmm-monitor", "pw")
	ctx := context.Background()
	s, err := c.Poll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.System.SerialNumber != "CZJ1234ABC" || s.System.UUID != "30393137-3136-5a43-4a31-323334414243" ||
		s.System.HealthRollup != "Critical" || s.System.MemoryGiB != 256 || s.BMC.Model != "iLO 5" {
		t.Fatalf("system/bmc: %+v %+v", s.System, s.BMC)
	}
	byName := map[string]string{}
	for _, comp := range s.Components {
		byName[comp.Kind+"/"+comp.Name] = comp.Health
	}
	want := map[string]string{
		"system/System": "Warning", "fan/Fan 1": "OK", "fan/Fan 3": "Critical",
		"temperature/01-Inlet Ambient": "OK", "power_supply/HpeServerPowerSupply": "OK",
		"power_supply/Power Supply 2": "Warning", "storage_controller/HPE Smart Array P408i-a SR Gen10": "OK",
		"drive/Slot=0:Port=1I:Box=1:Bay=1": "Critical", "volume/Logical Drive 1": "Warning",
		"memory/PROC 1 DIMM 1": "OK", "processor/Proc 1": "OK",
	}
	for k, h := range want {
		if got, ok := byName[k]; !ok || got != h {
			t.Errorf("component %s = %q (present %v), want %q", k, got, ok, h)
		}
	}
	if len(byName) != len(want) {
		t.Errorf("components: %v", byName)
	}
	if len(s.Events) != 2 || s.Events[0].ID != "3" || !s.Events[1].Repaired {
		t.Fatalf("events: %+v", s.Events)
	}
	if len(s.Firmware) != 2 {
		t.Fatalf("firmware: %+v", s.Firmware)
	}
	if f.logins != 1 {
		t.Fatalf("logins = %d", f.logins)
	}

	// An expired session is renewed transparently.
	f.mu.Lock()
	f.expireOnce = true
	f.mu.Unlock()
	if _, err := c.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if f.logins != 2 {
		t.Fatalf("logins after expiry = %d", f.logins)
	}
	c.Close(ctx)
	if f.logouts != 1 {
		t.Fatalf("logouts = %d", f.logouts)
	}
}

func TestWrongPassword(t *testing.T) {
	_, addr, fp := startILO(t)
	_, err := New(addr, fp, "rmm-monitor", "nope").Poll(context.Background())
	if err == nil || !strings.Contains(err.Error(), "login refused") {
		t.Fatalf("err = %v", err)
	}
}

func TestCrossOriginLinksStayHome(t *testing.T) {
	c := New("10.0.0.5", strings.Repeat("ab", 32), "u", "p")
	if got := c.abs("https://evil.example/redfish/v1/"); strings.Contains(got, "evil") {
		t.Fatalf("cross-origin link followed: %s", got)
	}
	if got := c.abs("/redfish/v1/Systems/1/"); got != "https://10.0.0.5/redfish/v1/Systems/1/" {
		t.Fatalf("abs = %s", got)
	}
}

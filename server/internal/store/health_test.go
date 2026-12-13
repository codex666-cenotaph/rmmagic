package store

import "testing"

func ptr(n int) *int { return &n }

func TestMapHealth(t *testing.T) {
	cases := []struct {
		name      string
		checkType string
		warnCodes []int32
		exitCode  *int
		output    string
		want      string
	}{
		{"exit zero healthy", CheckExitCode, nil, ptr(0), "", HealthHealthy},
		{"exit warning code", CheckExitCode, []int32{1}, ptr(1), "", HealthWarning},
		{"exit other critical", CheckExitCode, []int32{1}, ptr(2), "", HealthCritical},
		{"exit nil critical", CheckExitCode, nil, nil, "", HealthCritical},
		{"output healthy token", CheckOutput, nil, ptr(0), "all good\nHEALTH=healthy\n", HealthHealthy},
		{"output warning token", CheckOutput, nil, ptr(0), "HEALTH: warning", HealthWarning},
		{"output critical token", CheckOutput, nil, ptr(0), "HEALTH=critical", HealthCritical},
		{"output fail alias", CheckOutput, nil, ptr(0), "health=fail", HealthCritical},
		{"output last wins", CheckOutput, nil, ptr(0), "HEALTH=critical\nHEALTH=healthy", HealthHealthy},
		{"output no token unknown", CheckOutput, nil, ptr(0), "nothing here", HealthUnknown},
		{"none ignored", CheckNone, nil, ptr(0), "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := MapHealth(c.checkType, c.warnCodes, c.exitCode, c.output)
			if got != c.want {
				t.Fatalf("MapHealth(%q) = %q, want %q", c.checkType, got, c.want)
			}
		})
	}
}

func TestMapHealthNamesIssues(t *testing.T) {
	out := "[OK]   CPU-load 1%\n[INFO] 0 critical en 0 error event(s)\n       - PendingFileRenameOperations aanwezig\n[WARN] reboot pending\nHEALTH=warning\n"
	status, msg := MapHealth(CheckOutput, nil, ptr(0), out)
	if status != HealthWarning || msg != "reboot pending" {
		t.Fatalf("got %q %q, want warning %q", status, msg, "reboot pending")
	}
	_, msg = MapHealth(CheckOutput, nil, ptr(0), "[WARN] disk C: 91%\n[CRIT] service down\nHEALTH=critical")
	if msg != "disk C: 91%; service down" {
		t.Fatalf("got %q", msg)
	}
	_, msg = MapHealth(CheckOutput, nil, ptr(0), "HEALTH=warning")
	if msg != "output reported warning" {
		t.Fatalf("got %q", msg)
	}
}

func TestSummarizeHealthPendingReboot(t *testing.T) {
	cases := []struct {
		name   string
		checks []DeviceHealthCheck
		status string
		reason string
	}{
		{"reboot only", []DeviceHealthCheck{{Status: HealthWarning, Message: "reboot pending"}, {Status: HealthHealthy}}, HealthWarning, HealthReasonPendingReboot},
		{"dutch herstart", []DeviceHealthCheck{{Status: HealthWarning, Message: "herstart vereist"}}, HealthWarning, HealthReasonPendingReboot},
		{"reboot and other warning", []DeviceHealthCheck{{Status: HealthWarning, Message: "reboot pending; disk C: 91%"}}, HealthWarning, ""},
		{"second check other warning", []DeviceHealthCheck{{Status: HealthWarning, Message: "reboot pending"}, {Status: HealthWarning, Message: "time not synced"}}, HealthWarning, ""},
		{"critical wins", []DeviceHealthCheck{{Status: HealthWarning, Message: "reboot pending"}, {Status: HealthCritical, Message: "down"}}, HealthCritical, ""},
		{"generic warning", []DeviceHealthCheck{{Status: HealthWarning, Message: "output reported warning"}}, HealthWarning, ""},
		{"no checks", nil, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := SummarizeHealth(c.checks)
			if h.Status != c.status || h.Reason != c.reason {
				t.Fatalf("got %+v, want %s/%s", h, c.status, c.reason)
			}
		})
	}
}

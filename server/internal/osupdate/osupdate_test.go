package osupdate

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func TestScriptPerOS(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		lang, body, ok := Script(goos)
		if !ok || lang == "" || body == "" {
			t.Errorf("%s: no script", goos)
		}
	}
	if _, body, _ := Script("windows"); !strings.Contains(body, "\r\n") || strings.Contains(strings.ReplaceAll(body, "\r\n", ""), "\n") {
		t.Error("windows script must use CRLF line endings throughout")
	}
	if Supported("plan9") {
		t.Error("plan9 should be unsupported")
	}
}

func TestParamsRoundTrip(t *testing.T) {
	in := Params{Action: ActionInstall, Include: IncludeSecurity, AllowUpgrade: true, Reboot: RebootIfRequired}
	if got := ParseParams(in.JSON()); got != in {
		t.Fatalf("round trip: got %+v want %+v", got, in)
	}
	scan := ParseParams(Params{Action: ActionScan, Include: "ignored"}.JSON())
	if scan.Action != ActionScan || scan.Include != "" {
		t.Fatalf("scan params carry install fields: %+v", scan)
	}
}

func TestParseInstallKeepsLastScan(t *testing.T) {
	out := strings.Join([]string{
		"OSU os_name=Ubuntu",
		"OSU os_version=22.04.4 LTS",
		"OSU os_build=5.15.0-105-generic",
		"OSU class=server",
		"OSU scan_begin=1",
		"OSU source=apt",
		"OSU update=libc6\tlibc6 2.35-0ubuntu3.7\t2.35-0ubuntu3.7\t2.35-0ubuntu3.6\t1\tsecurity\t1",
		"OSU update=curl\tcurl 8.5\t8.5\t8.4\t0\tupdate\t0",
		"OSU pending=2",
		"OSU security=1",
		"OSU reboot_required=0",
		"== installing ==",
		"Setting up libc6 ...",
		"OSU scan_begin=1",
		"OSU source=apt",
		"OSU latest_version=24.04.1 LTS",
		"OSU upgrade_available=1",
		"OSU update=release-upgrade\tUbuntu 24.04.1 LTS\t24.04.1 LTS\t22.04\t0\tupgrade\t1",
		"OSU pending=0",
		"OSU security=0",
		"OSU reboot_required=1",
		"OSU installed=2",
		"OSU install_status=ok",
		"OSU rebooting=1",
	}, "\r\n")
	r := Parse(out)
	if !r.Scanned || r.OSName != "Ubuntu" || r.OSBuild != "5.15.0-105-generic" || r.Class != "server" {
		t.Fatalf("identity: %+v", r)
	}
	if len(r.Updates) != 1 || r.Updates[0].Category != "upgrade" || !r.Updates[0].Reboot {
		t.Fatalf("updates should be the post-install scan only: %+v", r.Updates)
	}
	if r.Pending != 0 || !r.RebootRequired || r.LatestVersion != "24.04.1 LTS" || !r.UpgradeAvailable {
		t.Fatalf("scalars: %+v", r)
	}
	if r.Installed != 2 || r.InstallStatus != "ok" || !r.Rebooting {
		t.Fatalf("install: %+v", r)
	}
}

func TestParseDefinitionsNotSecurity(t *testing.T) {
	// An older script still flags definition updates as security.
	r := Parse("OSU update=KB2267602\tSecurity Intelligence Update for Microsoft Defender Antivirus\t\t\t1\tdefinitions\t0\n")
	if len(r.Updates) != 1 || r.Updates[0].Security || r.Updates[0].Category != "definitions" {
		t.Fatalf("definitions update = %+v", r.Updates)
	}
}

func TestParseFailedRun(t *testing.T) {
	r := Parse("OSU os_name=macOS\nOSU error=the agent must run as root\n")
	if r.Scanned || r.Error == "" || r.OSName != "macOS" {
		t.Fatalf("got %+v", r)
	}
	if msg := failureMessage("timed_out", "line one\nOSU x=1\nlast words\n"); msg != "scan timed out: line one / last words" {
		t.Fatalf("failureMessage: %q", msg)
	}
}

func TestClipKeepsUTF8(t *testing.T) {
	s := clip(strings.Repeat("é", 10), 5) // 2 bytes each
	if s != "éé" {
		t.Fatalf("got %q", s)
	}
	if clip("a\xffb", 10) != "a�b" {
		t.Fatal("invalid UTF-8 not replaced")
	}
}

func mustSched(t *testing.T, kind string, days []int, start string, mins int, tz string) Schedule {
	t.Helper()
	s, err := NewSchedule(kind, days, start, mins, tz)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestScheduleWindow(t *testing.T) {
	// Saturdays 22:00-02:00 Amsterdam time: spans midnight.
	s := mustSched(t, ScheduleWindow, []int{6}, "22:00", 240, "Europe/Amsterdam")
	ams, _ := time.LoadLocation("Europe/Amsterdam")
	sat := time.Date(2026, 12, 5, 0, 0, 0, 0, ams) // a Saturday
	if sat.Weekday() != time.Saturday {
		t.Fatal("test date is not a Saturday")
	}
	cases := []struct {
		at   time.Time
		open bool
	}{
		{sat.Add(21*time.Hour + 59*time.Minute), false},
		{sat.Add(22 * time.Hour), true},
		{sat.Add(25 * time.Hour), true}, // Sunday 01:00, still Saturday's window
		{sat.Add(26 * time.Hour), false},
		{sat.Add(-24*time.Hour + 23*time.Hour), false}, // Friday 23:00
	}
	for _, c := range cases {
		start, end, open := s.Current(c.at)
		if open != c.open {
			t.Errorf("%v: open=%v want %v", c.at, open, c.open)
		}
		if open && (!start.Equal(sat.Add(22*time.Hour)) || end.Sub(start) != 4*time.Hour) {
			t.Errorf("%v: window %v-%v", c.at, start, end)
		}
	}
	if next := s.Next(sat.Add(23 * time.Hour)); !next.Equal(sat.AddDate(0, 0, 7).Add(22 * time.Hour)) {
		t.Errorf("next: %v", next)
	}
}

func TestScheduleDailyAndValidation(t *testing.T) {
	s := mustSched(t, ScheduleDaily, []int{1}, "12:30", 60, "")
	day := time.Date(2026, 12, 7, 12, 45, 0, 0, time.UTC)
	if _, _, open := s.Current(day); !open {
		t.Error("daily window should be open at 12:45")
	}
	if s.Days != nil {
		t.Error("daily schedule keeps no weekdays")
	}
	bad := []struct {
		kind  string
		days  []int
		start string
		mins  int
		tz    string
	}{
		{ScheduleWindow, nil, "01:00", 60, "UTC"},
		{ScheduleWindow, []int{7}, "01:00", 60, "UTC"},
		{ScheduleDaily, nil, "24:00", 60, "UTC"},
		{ScheduleDaily, nil, "01:00", 10, "UTC"},
		{ScheduleDaily, nil, "01:00", 60, "Mars/Olympus"},
		{"weekly", nil, "01:00", 60, "UTC"},
	}
	for _, b := range bad {
		if _, err := NewSchedule(b.kind, b.days, b.start, b.mins, b.tz); err == nil {
			t.Errorf("accepted %+v", b)
		}
	}
}

func TestEffectiveClass(t *testing.T) {
	if EffectiveClass([]string{"prod", "server"}, "workstation") != ClassServer {
		t.Error("server tag must win")
	}
	if EffectiveClass([]string{"workstation"}, "server") != ClassWorkstation {
		t.Error("workstation tag must win over detection")
	}
	if EffectiveClass(nil, "server") != ClassServer || EffectiveClass(nil, "") != "" {
		t.Error("detection fallback")
	}
}

func TestPolicyTarget(t *testing.T) {
	now := time.Now()
	fresh := now.Add(-time.Hour)
	pol := store.OSUpdatePolicy{ID: uuid.New(), DeviceClass: ClassServer, Include: IncludeAll, Reboot: RebootIfRequired}
	linux := store.Device{ID: uuid.New(), OS: "linux"}
	st := &store.DeviceOSStatus{DetectedClass: "server", ScannedAt: &fresh, PendingCount: 3}

	if why := PolicyTarget(pol, linux, st, nil, now); why != "" {
		t.Fatalf("should target: %s", why)
	}
	if PolicyTarget(pol, store.Device{OS: "freebsd"}, nil, nil, now) == "" {
		t.Error("unsupported OS targeted")
	}
	if PolicyTarget(pol, linux, nil, nil, now) == "" {
		t.Error("unscanned device has no class; a server policy must skip it")
	}
	if PolicyTarget(pol, linux, st, map[string]bool{ActionInstall: true}, now) == "" {
		t.Error("install in flight should skip")
	}
	sec := pol
	sec.Include = IncludeSecurity
	if PolicyTarget(sec, linux, st, nil, now) != "up to date" {
		t.Error("no security updates pending: skip")
	}
	st2 := *st
	st2.PendingCount = 0
	st2.RebootRequired = true
	if PolicyTarget(pol, linux, &st2, nil, now) != "" {
		t.Error("a pending reboot should still run when the policy reboots if required")
	}
	osf := pol
	osf.OSFilter = []string{"windows"}
	if PolicyTarget(osf, linux, st, nil, now) == "" {
		t.Error("os filter ignored")
	}
	all := pol
	all.DeviceClass = ClassAll
	if PolicyTarget(all, linux, nil, nil, now) != "" {
		t.Error("an all-devices policy should take unscanned devices")
	}
}

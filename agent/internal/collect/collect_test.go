package collect

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/shirou/gopsutil/v4/disk"
)

func TestSkipVolume(t *testing.T) {
	full := &disk.UsageStat{Total: 100, Used: 100, Free: 0}
	half := &disk.UsageStat{Total: 100, Used: 50, Free: 50}
	cases := []struct {
		p    disk.PartitionStat
		u    *disk.UsageStat
		skip bool
	}{
		{disk.PartitionStat{Mountpoint: "D:", Fstype: "CDFS", Opts: []string{"ro"}}, full, true},
		{disk.PartitionStat{Mountpoint: "D:", Fstype: "UDF", Opts: []string{"ro"}}, full, true},
		{disk.PartitionStat{Mountpoint: "/snap/core/1", Fstype: "squashfs"}, full, true},
		{disk.PartitionStat{Mountpoint: "E:", Fstype: "FAT32", Opts: []string{"ro"}}, full, true},
		{disk.PartitionStat{Mountpoint: "C:", Fstype: "NTFS", Opts: []string{"rw"}}, full, false},
		{disk.PartitionStat{Mountpoint: "E:", Fstype: "FAT32", Opts: []string{"ro"}}, half, false},
		{disk.PartitionStat{Mountpoint: "/", Fstype: "ext4", Opts: []string{"rw"}}, half, false},
	}
	for _, c := range cases {
		if got := skipVolume(c.p, c.u); got != c.skip {
			t.Errorf("%s %s: got %v want %v", c.p.Mountpoint, c.p.Fstype, got, c.skip)
		}
	}
}

func TestReadIdentity(t *testing.T) {
	root := t.TempDir()
	write := func(rel, v string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	write("sys/class/dmi/id/sys_vendor", "HPE\n")
	write("sys/class/dmi/id/product_name", "ProLiant DL380 Gen10\n")
	write("sys/class/dmi/id/product_serial", "CZJ1234ABC\n")
	write("sys/class/dmi/id/product_uuid", "30393137-3136-5A43-4A31-323334414243\n")
	write("etc/machine-id", "0123456789abcdef0123456789abcdef\n")
	var hw Hardware
	readIdentity(&hw, root)
	if hw.SystemVendor != "HPE" || hw.SystemModel != "ProLiant DL380 Gen10" || hw.SystemSerial != "CZJ1234ABC" ||
		hw.SystemUUID != "30393137-3136-5a43-4a31-323334414243" || hw.MachineID != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("identity = %+v", hw)
	}
	var empty Hardware
	readIdentity(&empty, t.TempDir())
	if empty.SystemSerial != "" || empty.MachineID != "" {
		t.Fatalf("missing files should leave fields empty: %+v", empty)
	}
}
